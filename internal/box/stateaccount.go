package box

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"
)

// Once the personal account is one account, new boxes run as "default", but a
// project used under the box token's old account name keeps its box: every key
// here is a hash with that name in it, so another name means an empty box. The
// session layer asks with these which name a project's state is under.

// HasState reports whether the conversations folder or the kept-folder store of
// (workspace, account, profile) is on disk. workspace is the real path, as for
// ConversationsKeyFor. When it cannot tell, it says yes: a wrong "no" would
// give the project an empty box.
func (m *Manager) HasState(workspace, account, profile string) bool {
	key := m.ConversationsKeyFor(workspace, account, profile)
	if key == "" {
		return false
	}
	for _, dir := range []string{ConversationsDir(m.opts.StateRoot, key), KeptStoreDir(m.opts.StateRoot, key)} {
		if _, err := os.Lstat(dir); !errors.Is(err, fs.ErrNotExist) {
			return true
		}
	}
	return false
}

// HomeHasConversations reports whether the home of box name holds chats: a box
// from before the conversations folders (#330) kept them there, and nothing
// else says that the box was used.
func (m *Manager) HomeHasConversations(name string) bool {
	return isBoxName(name) && holdsConversations(context.Background(), m.stateDir(name))
}

// Pause runs fn while the usage data takes no transcript in, waiting for that
// until ctx ends. fn is given move, to call before a transcript or a folder of
// them is renamed.
type Pause func(ctx context.Context, fn func(move func(from, to string) error) error) error

// SetPause sets what FoldConversations holds off the usage data with; nil, the
// default, folds with only the adopt hook told.
func (m *Manager) SetPause(p Pause) {
	m.mu.Lock()
	m.pause = p
	m.mu.Unlock()
}

// foldWait bounds one fold, the waits for a usage pass and for other boxes to
// start included: a spawn waits with it, and the usage data and every other box
// start wait for its moves (a variable so a test can lower it).
var foldWait = 10 * time.Second

// FoldConversations moves the chats that (workspace, from, profile) has into the
// conversations folder of (workspace, to, profile), so /resume lists both. Only
// chats (<id>.jsonl and the folder beside it) move: `memory` belongs to the
// account whose notes ledger names it, and stays. A name the target already has
// stays too, in the from folder.
//
// The caller has checked that no live session writes in the from folder; a box
// this process counts live on it refuses the fold as well. An error leaves what
// is not moved in place, and the next call moves it. ctx, and foldWait, end the
// whole fold between two moves.
func (m *Manager) FoldConversations(ctx context.Context, workspace, from, to, profile string) error {
	src, dst := m.ConversationsKeyFor(workspace, from, profile), m.ConversationsKeyFor(workspace, to, profile)
	if src == "" || src == dst {
		return nil
	}
	return m.fold(ctx, foldSource{dir: ConversationsDir(m.opts.StateRoot, src), rel: ".", take: isChatEntry, busy: func() string {
		for name, key := range m.conv {
			if key == src && m.active[name] > 0 {
				return name
			}
		}
		return ""
	}}, dst)
}

// FoldHome is FoldConversations out of the home of box name: a box from before
// the conversations folders (#330) has its chats there, and one that is not
// started again never gives them to a folder (adoptConversations). except is the
// ids of the chats that stay: the home does not say which profile's a chat is.
func (m *Manager) FoldHome(ctx context.Context, name, workspace, to, profile string, except map[string]bool) error {
	dst := m.ConversationsKeyFor(workspace, to, profile)
	if dst == "" || !isBoxName(name) {
		return nil
	}
	take := func(n string, dir bool) bool {
		return isChatEntry(n, dir) && !except[strings.TrimSuffix(n, chatSuffix)]
	}
	return m.fold(ctx, foldSource{dir: m.stateDir(name), rel: conversationsRel, take: take, busy: func() string {
		if m.active[name] > 0 {
			return name
		}
		return ""
	}}, dst)
}

// foldSource is a place chats are folded out of: the workspace folders in rel
// under dir. take says which of their entries are the chats to move. busy names a
// live box that writes there, "" for none; it is called with mu held.
type foldSource struct {
	dir, rel string
	take     func(name string, dir bool) bool
	busy     func() string
}

// projects is the folder the workspace folders are in, on the host.
func (s foldSource) projects() string { return filepath.Join(s.dir, filepath.FromSlash(s.rel)) }

// open is an os.Root on s.dir, nil when there is nothing to fold: the folder is
// not there, or a part of the way to it is not a real directory (a box writes in
// its home, and a link there is never followed).
func (s foldSource) open() (*os.Root, error) {
	if fi, err := os.Lstat(s.dir); errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	} else if err != nil {
		return nil, fmt.Errorf("box: checking %s: %w", s.dir, err)
	} else if !fi.IsDir() {
		return nil, fmt.Errorf("box: %s is not a plain directory (%s)", s.dir, fi.Mode().Type())
	}
	root, err := os.OpenRoot(s.dir)
	if err != nil {
		return nil, fmt.Errorf("box: opening %s: %w", s.dir, err)
	}
	parts := strings.Split(s.rel, "/")
	for i := range parts {
		fi, err := root.Lstat(strings.Join(parts[:i+1], "/"))
		if err == nil && fi.IsDir() {
			continue
		}
		root.Close()
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return nil, fmt.Errorf("box: checking %s: %w", s.projects(), err)
		}
		return nil, nil
	}
	return root, nil
}

// fold moves the chats of src into the conversations folder of key dst.
func (m *Manager) fold(ctx context.Context, src foldSource, dst string) error {
	ctx, cancel := context.WithTimeout(ctx, foldWait)
	defer cancel()
	from, err := src.open()
	if err != nil || from == nil {
		return err
	}
	defer from.Close()
	// Every spawn asks: no pause when there is nothing that can move.
	look, err := m.lookFold(ctx, from, src, dst)
	if err != nil {
		return err
	}
	id := src.dir + "\x00" + dst
	m.mu.Lock()
	pause, hook, said := m.pause, m.adopt, m.foldStuck[id]
	m.mu.Unlock()
	if look.movable == 0 || look.sum == said {
		if look.stuck != "" {
			m.foldStays(id, look.sum, src, look.stuck)
		}
		return nil
	}
	if pause == nil {
		pause = func(_ context.Context, fn func(func(from, to string) error) error) error {
			if hook == nil {
				return fn(nil)
			}
			tell, done := hook()
			defer done()
			return fn(tell)
		}
	}
	moved := 0
	err = pause(ctx, func(move func(from, to string) error) error {
		if err := m.lockOp(ctx); err != nil {
			return err
		}
		defer m.opMu.Unlock()
		var err error
		moved, err = m.foldLocked(ctx, src, from, dst, move)
		return err
	})
	if err != nil {
		return err
	}
	if moved == 0 {
		// Nothing says why, but nothing will be different next time either.
		m.foldStays(id, look.sum, src, cmp.Or(look.stuck, "the folder takes no new name"))
	}
	return nil
}

// foldStays remembers, and says once, that what a look with sum found in src
// stays there.
func (m *Manager) foldStays(id, sum string, src foldSource, why string) {
	m.mu.Lock()
	known := m.foldStuck[id] == sum
	if m.foldStuck == nil {
		m.foldStuck = map[string]string{}
	}
	m.foldStuck[id] = sum
	m.mu.Unlock()
	if !known {
		log.Printf("box: some chats in %s cannot move and stay there: %s", src.projects(), why)
	}
}

// foldLook is what a look at a fold found.
type foldLook struct {
	movable int    // chat entries the target can take, as far as a look can tell
	stuck   string // the first of those it cannot, "" for none
	sum     string // changes when an entry or a folder that decides it does
}

// lookFold looks at every chat entry of src, opened as from, without moving any, and
// reads no more entries than a pass does: what is past the cap, the pass would
// not reach either.
func (m *Manager) lookFold(ctx context.Context, from *os.Root, src foldSource, dst string) (foldLook, error) {
	var l foldLook
	var to *os.Root // nil: not made yet, and takes everything
	toDir := ConversationsDir(m.opts.StateRoot, dst)
	if fi, err := os.Lstat(toDir); err == nil && fi.IsDir() {
		if to, err = os.OpenRoot(toDir); err != nil {
			return l, fmt.Errorf("box: opening conversations folder: %w", err)
		}
		defer to.Close()
	} else if err == nil {
		return l, fmt.Errorf("box: conversations folder %s is not a plain directory (%s)", dst, fi.Mode().Type())
	} else if !errors.Is(err, fs.ErrNotExist) {
		return l, fmt.Errorf("box: checking conversations folder %s: %w", dst, err)
	}
	h := sha256.New()
	stay := func(name, why string) {
		fmt.Fprintf(h, "stays %q %s\n", name, why)
		if l.stuck == "" {
			l.stuck = fmt.Sprintf("%q: %s", name, why) // a box wrote the name
		}
	}
	read, cut := 0, false
	next := func() bool {
		read++
		cut = cut || read > maxAdoptEntries
		return !cut
	}
	err := eachEntry(ctx, from, src.rel, func(ws fs.DirEntry) bool {
		if !next() {
			return false
		}
		if !ws.IsDir() {
			return true
		}
		slug := ws.Name()
		takes, mode := true, fs.FileMode(0)
		if to != nil {
			fi, err := to.Lstat(slug)
			if takes = errors.Is(err, fs.ErrNotExist) || err == nil && fi.IsDir(); err == nil {
				mode = fi.Mode()
			}
		}
		if fi, err := ws.Info(); err == nil {
			fmt.Fprintf(h, "%q %v %v\n", slug, fi.Mode(), mode)
		}
		err := eachEntry(ctx, from, path.Join(src.rel, slug), func(e fs.DirEntry) bool {
			if !next() {
				return false
			}
			if (!e.Type().IsRegular() && !e.IsDir()) || !src.take(e.Name(), e.IsDir()) {
				return true
			}
			name := slug + "/" + e.Name()
			if !takes {
				stay(name, "something that is not a folder has the name of its workspace folder")
				return true
			}
			if to != nil {
				if there, err := to.Lstat(name); err == nil {
					// One file under both names is a move that stopped.
					if fi, err := e.Info(); err != nil || !e.Type().IsRegular() || !os.SameFile(fi, there) {
						stay(name, "its name is taken")
						return true
					}
				}
			}
			fmt.Fprintf(h, "%q\n", name)
			l.movable++
			return true
		})
		if err != nil && ctx.Err() == nil {
			stay(slug, "it cannot be read")
		}
		return ctx.Err() == nil && !cut
	})
	if err = cmp.Or(ctx.Err(), err); err != nil {
		return l, fmt.Errorf("box: looking for conversations to move into %s: %w", dst, err)
	}
	if cut && l.movable == 0 {
		stay(src.rel, fmt.Sprintf("it holds more than %d entries", maxAdoptEntries))
	}
	l.sum = hex.EncodeToString(h.Sum(nil))
	return l, nil
}

// foldLocked does the moves and returns how many it made. Caller holds opMu, so
// no box starts on either folder meanwhile.
func (m *Manager) foldLocked(ctx context.Context, src foldSource, from *os.Root, dst string, move func(from, to string) error) (int, error) {
	m.mu.Lock()
	busy := src.busy()
	m.mu.Unlock()
	if busy != "" {
		return 0, fmt.Errorf("box: %s is in use by the live box %s", src.projects(), busy)
	}
	toDir, err := ensureConversationsDir(m.opts.StateRoot, dst)
	if err != nil {
		return 0, err
	}
	to, err := os.OpenRoot(toDir)
	if err != nil {
		return 0, fmt.Errorf("box: opening conversations folder: %w", err)
	}
	defer to.Close()
	a := adoption{ctx: ctx, hook: move, home: from, rel: src.rel, conv: to, from: src.projects(), to: toDir, take: src.take}
	a.run()
	if a.moved > 0 {
		log.Printf("box: moved %d conversation file(s) or folder(s) from %s into conversations folder %s", a.moved, a.from, dst)
	}
	if a.err != nil {
		return a.moved, fmt.Errorf("box: moving conversations of %s into %s: %w", a.from, dst, a.err)
	}
	if a.moved == 0 && a.failed != nil && !errors.Is(a.failed, fs.ErrPermission) {
		// A full disk, say: it passes without a change that the next look sees.
		return 0, fmt.Errorf("box: moving conversations of %s into %s: %w", a.from, dst, a.failed)
	}
	if a.cut && a.moved > 0 {
		return a.moved, fmt.Errorf("box: %s holds more than %d entries; the rest moves on a later start", a.from, maxAdoptEntries)
	}
	return a.moved, nil
}

// chatSuffix ends the name of a chat's transcript; the rest is its id, which is
// also the name of the folder beside it.
const chatSuffix = ".jsonl"

// isChatEntry reports whether an entry of a workspace folder belongs to a chat:
// its transcript, or the folder of its subagents and tool results. In any case,
// since a macOS disk folds case.
func isChatEntry(name string, dir bool) bool {
	if dir {
		return !strings.EqualFold(name, "memory")
	}
	return filepath.Ext(name) == chatSuffix
}

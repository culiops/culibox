package box

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"os"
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

// foldWait bounds how long a fold waits for a usage pass and for other boxes to
// start: a spawn waits with it (a variable so a test can lower it).
var foldWait = 10 * time.Second

// FoldConversations moves the chats that (workspace, from, profile) has into the
// conversations folder of (workspace, to, profile), so /resume lists both. Only
// chats (<id>.jsonl and the folder beside it) move: `memory` belongs to the
// account whose notes ledger names it, and stays. A name the target already has
// stays too, in the from folder.
//
// The caller has checked that no live session writes in the from folder; a box
// this process counts live on it refuses the fold as well. An error leaves what
// is not moved in place, and the next call moves it. ctx ends the whole fold.
func (m *Manager) FoldConversations(ctx context.Context, workspace, from, to, profile string) error {
	src, dst := m.ConversationsKeyFor(workspace, from, profile), m.ConversationsKeyFor(workspace, to, profile)
	if src == "" || src == dst {
		return nil
	}
	fromDir := ConversationsDir(m.opts.StateRoot, src)
	if fi, err := os.Lstat(fromDir); errors.Is(err, fs.ErrNotExist) {
		return nil
	} else if err != nil {
		return fmt.Errorf("box: checking conversations folder %s: %w", src, err)
	} else if !fi.IsDir() {
		return fmt.Errorf("box: conversations folder %s is not a plain directory (%s)", src, fi.Mode().Type())
	}
	if !m.foldable(ctx, src, dst) {
		return nil // every spawn asks: no wait when there is nothing to move
	}
	m.mu.Lock()
	pause, hook := m.pause, m.adopt
	m.mu.Unlock()
	if pause == nil {
		pause = func(_ context.Context, fn func(func(from, to string) error) error) error { return fn(hook) }
	}
	wait, cancel := context.WithTimeout(ctx, foldWait)
	defer cancel()
	return pause(wait, func(move func(from, to string) error) error {
		// Bounded too: a box being created holds opMu, and the usage data must
		// not stay paused for that long.
		if err := m.lockOp(wait); err != nil {
			return err
		}
		defer m.opMu.Unlock()
		return m.foldLocked(ctx, src, dst, move)
	})
}

// foldable reports whether folder src has a chat entry that folder dst lacks. A
// doubt is a yes, and the fold itself then says what is wrong.
func (m *Manager) foldable(ctx context.Context, src, dst string) bool {
	from, err := os.OpenRoot(ConversationsDir(m.opts.StateRoot, src))
	if err != nil {
		return true
	}
	defer from.Close()
	to, err := os.OpenRoot(ConversationsDir(m.opts.StateRoot, dst))
	if err != nil {
		to = nil // not made yet: every chat is one it lacks
	} else {
		defer to.Close()
	}
	found := false
	err = eachEntry(ctx, from, ".", func(ws fs.DirEntry) bool {
		if !ws.IsDir() {
			return true
		}
		err := eachEntry(ctx, from, ws.Name(), func(e fs.DirEntry) bool {
			if (!e.Type().IsRegular() && !e.IsDir()) || !isChatEntry(e.Name(), e.IsDir()) {
				return true
			}
			if to != nil {
				if _, err := to.Lstat(ws.Name() + "/" + e.Name()); err == nil {
					return true
				}
			}
			found = true
			return false
		})
		found = found || err != nil
		return !found
	})
	return found || err != nil
}

// foldLocked does the moves. Caller holds opMu, so no box starts on either
// folder meanwhile.
func (m *Manager) foldLocked(ctx context.Context, src, dst string, move AdoptHook) error {
	m.mu.Lock()
	for name, key := range m.conv {
		if key == src && m.active[name] > 0 {
			m.mu.Unlock()
			return fmt.Errorf("box: conversations folder %s is in use by the live box %s", src, name)
		}
	}
	m.mu.Unlock()
	toDir, err := ensureConversationsDir(m.opts.StateRoot, dst)
	if err != nil {
		return err
	}
	fromDir := ConversationsDir(m.opts.StateRoot, src)
	from, err := os.OpenRoot(fromDir)
	if err != nil {
		return fmt.Errorf("box: opening conversations folder: %w", err)
	}
	defer from.Close()
	to, err := os.OpenRoot(toDir)
	if err != nil {
		return fmt.Errorf("box: opening conversations folder: %w", err)
	}
	defer to.Close()
	a := adoption{ctx: ctx, hook: move, home: from, rel: ".", conv: to, from: fromDir, to: toDir, take: isChatEntry}
	a.run()
	if a.moved > 0 {
		log.Printf("box: moved %d conversation file(s) or folder(s) from conversations folder %s into %s", a.moved, src, dst)
	}
	if a.err != nil {
		return fmt.Errorf("box: moving conversations of %s into %s: %w", src, dst, a.err)
	}
	if a.cut {
		return fmt.Errorf("box: conversations folder %s holds more than %d entries; the rest moves on a later start", src, maxAdoptEntries)
	}
	return nil
}

// isChatEntry reports whether an entry of a workspace folder belongs to a chat:
// its transcript, or the folder of its subagents and tool results. In any case,
// since a macOS disk folds case.
func isChatEntry(name string, dir bool) bool {
	if dir {
		return !strings.EqualFold(name, "memory")
	}
	return filepath.Ext(name) == ".jsonl"
}

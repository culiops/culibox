package box

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const (
	foldFrom = "default"
	foldTo   = "claude-box"
)

// convFile writes a file in the conversations folder of (ws, acct, "p").
func convFile(t *testing.T, m *Manager, ws, acct, rel, body string) string {
	t.Helper()
	p := filepath.Join(ConversationsDir(m.opts.StateRoot, m.ConversationsKeyFor(ws, acct, "p")), rel)
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestHasState(t *testing.T) {
	m := newTestManager(t)
	ws := realTemp(t)
	if m.HasState(ws, foldTo, "p") {
		t.Fatal("state found where there is none")
	}
	convFile(t, m, ws, foldTo, "-w/a.jsonl", "A")
	if !m.HasState(ws, foldTo, "p") {
		t.Fatal("a conversations folder is not seen")
	}
	for name, got := range map[string]bool{
		"another account":   m.HasState(ws, foldFrom, "p"),
		"another profile":   m.HasState(ws, foldTo, "q"),
		"another workspace": m.HasState(ws+"x", foldTo, "p"),
		"no profile":        m.HasState(ws, foldTo, ""),
	} {
		if got {
			t.Errorf("%s: state found", name)
		}
	}
	// A kept store alone counts: the box would come back without its folders.
	if err := os.MkdirAll(KeptStoreDir(m.opts.StateRoot, m.ConversationsKeyFor(ws, foldTo, "q")), 0o700); err != nil {
		t.Fatal(err)
	}
	if !m.HasState(ws, foldTo, "q") {
		t.Fatal("a kept store is not seen")
	}
}

// A doubt counts as state: a wrong "none" would start an empty box.
func TestHasStateWhenItCannotTell(t *testing.T) {
	m := newTestManager(t)
	if err := os.MkdirAll(filepath.Join(m.opts.StateRoot, stateDirName), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(ConversationsRoot(m.opts.StateRoot), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if !m.HasState("/w", foldTo, "p") {
		t.Fatal("an unreadable conversations root reads as no state")
	}
}

func TestHomeHasConversations(t *testing.T) {
	m := newTestManager(t)
	ws := realTemp(t)
	name, err := m.BoxName(ws, BoxKey{Account: foldTo})
	if err != nil {
		t.Fatal(err)
	}
	if m.HomeHasConversations(name) {
		t.Fatal("a box with no home has chats")
	}
	seedProjects(t, m.stateDir(name), map[string]string{"-w/notes.txt": "x"})
	if m.HomeHasConversations(name) {
		t.Fatal("a home with no chat has chats")
	}
	seedProjects(t, m.stateDir(name), map[string]string{"-w/a.jsonl": "A"})
	if !m.HomeHasConversations(name) {
		t.Fatal("an old home's chat is not seen")
	}
	if m.HomeHasConversations("../x") {
		t.Fatal("a name that is not a box name was looked at")
	}
}

func TestFoldConversationsMovesChatsOnly(t *testing.T) {
	m := newTestManager(t)
	ws := realTemp(t)
	type mv struct{ from, to string }
	var moves []mv
	in, pauses := false, 0
	m.SetPause(func(_ context.Context, fn func(func(from, to string) error) error) error {
		in = true
		pauses++
		defer func() { in = false }()
		return fn(func(from, to string) error { moves = append(moves, mv{from, to}); return nil })
	})
	src := convFile(t, m, ws, foldFrom, "-w/d.jsonl", "D")
	convFile(t, m, ws, foldFrom, "-w/d/subagents/agent.jsonl", "S")
	mem := convFile(t, m, ws, foldFrom, "-w/memory/note.md", "N")
	other := convFile(t, m, ws, foldFrom, "-w/notes.txt", "T")
	taken := convFile(t, m, ws, foldFrom, "-w/both.jsonl", "from")
	kept := convFile(t, m, ws, foldTo, "-w/both.jsonl", "to")
	own := convFile(t, m, ws, foldTo, "-w/b.jsonl", "B")
	ownMem := convFile(t, m, ws, foldTo, "-w/memory/note.md", "M")

	if err := m.FoldConversations(context.Background(), ws, foldFrom, foldTo, "p"); err != nil {
		t.Fatal(err)
	}
	if in {
		t.Fatal("still inside the pause")
	}
	to := filepath.Dir(own)
	for p, want := range map[string]string{
		filepath.Join(to, "d.jsonl"):                 "D",
		filepath.Join(to, "d/subagents/agent.jsonl"): "S",
		own: "B", ownMem: "M", kept: "to", taken: "from", mem: "N", other: "T",
	} {
		if got := readOr(p); got != want {
			t.Errorf("%s = %q, want %q", p, got, want)
		}
	}
	if _, err := os.Lstat(src); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the chat is still in the default folder: %v", err)
	}
	if len(moves) != 2 {
		t.Errorf("the usage data was told of %v, want the chat and its side folder", moves)
	}
	// Again: nothing left to move, so the spawn that asks does not wait.
	if err := m.FoldConversations(context.Background(), ws, foldFrom, foldTo, "p"); err != nil || pauses != 1 {
		t.Fatalf("second fold: %v, the usage data was paused %d times, want 1", err, pauses)
	}
}

func TestFoldConversationsWithNothingToFold(t *testing.T) {
	m := newTestManager(t)
	ws := realTemp(t)
	m.SetPause(func(context.Context, func(func(from, to string) error) error) error {
		t.Error("the usage data was paused for nothing")
		return nil
	})
	if err := m.FoldConversations(context.Background(), ws, foldFrom, foldTo, "p"); err != nil {
		t.Fatal(err)
	}
	if m.HasState(ws, foldTo, "p") || m.HasState(ws, foldFrom, "p") {
		t.Fatal("a fold of nothing made state")
	}
	// The same key on both sides is nothing to do either.
	convFile(t, m, ws, foldFrom, "-w/d.jsonl", "D")
	if err := m.FoldConversations(context.Background(), ws, "", foldFrom, "p"); err != nil {
		t.Fatal(err)
	}
}

// A box that runs a session writes in the folder it mounts.
func TestFoldConversationsLeavesALiveBoxesFolder(t *testing.T) {
	m := newTestManager(t)
	ws := realTemp(t)
	if _, _, _, err := m.Wrap(context.Background(), ws, "s1", convKey("p"), []string{"bash"}, nil, nil); err != nil {
		t.Fatal(err)
	}
	src := convFile(t, m, ws, foldFrom, "-w/d.jsonl", "D")
	if err := m.FoldConversations(context.Background(), ws, foldFrom, foldTo, "p"); err == nil {
		t.Fatal("folded the folder of a live box")
	}
	if got := readOr(src); got != "D" {
		t.Fatalf("chat = %q", got)
	}
}

// A usage pass that does not end within the wait skips the fold, and nothing moved.
func TestFoldConversationsGivesUpOnTheWait(t *testing.T) {
	defer func(d time.Duration) { foldWait = d }(foldWait)
	foldWait = 30 * time.Millisecond
	ws := realTemp(t)
	t.Run("usage pass", func(t *testing.T) {
		m := newTestManager(t)
		m.SetPause(func(ctx context.Context, _ func(func(from, to string) error) error) error {
			<-ctx.Done()
			return ctx.Err()
		})
		src := convFile(t, m, ws, foldFrom, "-w/d.jsonl", "D")
		if err := m.FoldConversations(context.Background(), ws, foldFrom, foldTo, "p"); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("err = %v", err)
		}
		if got := readOr(src); got != "D" {
			t.Fatalf("chat = %q", got)
		}
	})
	t.Run("another box starting", func(t *testing.T) {
		m := newTestManager(t)
		src := convFile(t, m, ws, foldFrom, "-w/d.jsonl", "D")
		m.opMu.Lock()
		defer m.opMu.Unlock()
		if err := m.FoldConversations(context.Background(), ws, foldFrom, foldTo, "p"); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("err = %v", err)
		}
		if got := readOr(src); got != "D" {
			t.Fatalf("chat = %q", got)
		}
	})
}

// The usage data could not follow: the chat stays where its numbers are.
func TestFoldConversationsStopsWhenTheUsageDataFails(t *testing.T) {
	m := newTestManager(t)
	ws := realTemp(t)
	m.SetPause(func(_ context.Context, fn func(func(from, to string) error) error) error {
		return fn(func(_, _ string) error { return errors.New("db locked") })
	})
	src := convFile(t, m, ws, foldFrom, "-w/d.jsonl", "D")
	if err := m.FoldConversations(context.Background(), ws, foldFrom, foldTo, "p"); err == nil || !strings.Contains(err.Error(), "db locked") {
		t.Fatalf("err = %v", err)
	}
	if got := readOr(src); got != "D" {
		t.Fatalf("chat = %q", got)
	}
}

// A link in the default folder is never followed out of it.
func TestFoldConversationsFollowsNoLink(t *testing.T) {
	m := newTestManager(t)
	ws, out := realTemp(t), realTemp(t)
	if err := os.WriteFile(filepath.Join(out, "x.jsonl"), []byte("X"), 0o600); err != nil {
		t.Fatal(err)
	}
	from := filepath.Dir(filepath.Dir(convFile(t, m, ws, foldFrom, "-w/d.jsonl", "D")))
	if err := os.Symlink(out, filepath.Join(from, "-out")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(out, "x.jsonl"), filepath.Join(from, "-w", "l.jsonl")); err != nil {
		t.Fatal(err)
	}
	if err := m.FoldConversations(context.Background(), ws, foldFrom, foldTo, "p"); err != nil {
		t.Fatal(err)
	}
	if got := readOr(filepath.Join(out, "x.jsonl")); got != "X" {
		t.Fatalf("a file outside the folder moved: %q", got)
	}
	to := ConversationsDir(m.opts.StateRoot, m.ConversationsKeyFor(ws, foldTo, "p"))
	for _, rel := range []string{"-out", "-w/l.jsonl"} {
		if _, err := os.Lstat(filepath.Join(to, rel)); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s came over: %v", rel, err)
		}
	}
}

// countPauses makes m's fold count its pauses.
func countPauses(m *Manager) *int {
	n := new(int)
	m.SetPause(func(_ context.Context, fn func(func(from, to string) error) error) error {
		*n++
		return fn(func(_, _ string) error { return nil })
	})
	return n
}

// The box of a project used under the default name before v0.42 has its chats in
// its home. They go to the folder too: chats only, usage told, once.
func TestFoldHomeMovesAnOldHomesChats(t *testing.T) {
	m := newTestManager(t)
	ws := realTemp(t)
	name, _ := m.BoxName(ws, BoxKey{})
	home := m.stateDir(name)
	seedProjects(t, home, map[string]string{"-w/h.jsonl": "H", "-w/h/subagents/a.jsonl": "S", "-w/memory/n.md": "N"})
	var from []string
	m.SetPause(func(_ context.Context, fn func(func(from, to string) error) error) error {
		return fn(func(f, _ string) error { from = append(from, f); return nil })
	})
	if err := m.FoldHome(context.Background(), name, ws, foldTo, "p", nil); err != nil {
		t.Fatal(err)
	}
	to := filepath.Join(ConversationsDir(m.opts.StateRoot, m.ConversationsKeyFor(ws, foldTo, "p")), "-w")
	if readOr(filepath.Join(to, "h.jsonl")) != "H" || readOr(filepath.Join(to, "h/subagents/a.jsonl")) != "S" {
		t.Fatal("the home's chat is not in the folder")
	}
	if _, err := os.Lstat(filepath.Join(to, "memory")); !errors.Is(err, os.ErrNotExist) || readOr(filepath.Join(home, ".claude/projects/-w/memory/n.md")) != "N" {
		t.Fatalf("memory moved: %v", err)
	}
	if len(from) != 2 || !strings.HasPrefix(from[0], filepath.Join(home, ".claude", "projects", "-w")) {
		t.Fatalf("the usage data was told of %v", from)
	}
	from = nil
	if err := m.FoldHome(context.Background(), name, ws, foldTo, "p", nil); err != nil || from != nil {
		t.Fatalf("again: %v %v", err, from)
	}
	for _, none := range []string{"ab-box-000000000000", "../x"} {
		if err := m.FoldHome(context.Background(), none, ws, foldTo, "p", nil); err != nil {
			t.Errorf("%s: %v", none, err)
		}
	}
}

func TestFoldHomeLeavesALiveBox(t *testing.T) {
	m := newTestManager(t)
	ws := realTemp(t)
	name, _ := m.BoxName(ws, BoxKey{})
	seedProjects(t, m.stateDir(name), map[string]string{"-w/h.jsonl": "H"})
	m.acquire(name)
	if err := m.FoldHome(context.Background(), name, ws, foldTo, "p", nil); err == nil {
		t.Fatal("moved chats out of the home of a live box")
	}
	if got := readOr(filepath.Join(m.stateDir(name), ".claude/projects/-w/h.jsonl")); got != "H" {
		t.Fatalf("chat = %q", got)
	}
}

// A home whose projects folder is a link is not the box's own to move out of.
func TestFoldHomeFollowsNoLink(t *testing.T) {
	m := newTestManager(t)
	ws := realTemp(t)
	name, _ := m.BoxName(ws, BoxKey{})
	home := m.stateDir(name)
	if err := os.MkdirAll(filepath.Join(home, "x/-w"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, "x/-w/h.jsonl"), []byte("H"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(home, ".claude"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("../x", filepath.Join(home, ".claude/projects")); err != nil {
		t.Fatal(err)
	}
	if err := m.FoldHome(context.Background(), name, ws, foldTo, "p", nil); err != nil {
		t.Fatal(err)
	}
	if got := readOr(filepath.Join(home, "x/-w/h.jsonl")); got != "H" {
		t.Fatalf("chat = %q", got)
	}
}

// A crash between the link and the unlink leaves one file under two names, and
// what is written next would count under both.
func TestFoldFinishesAMoveThatStopped(t *testing.T) {
	m := newTestManager(t)
	ws := realTemp(t)
	src := convFile(t, m, ws, foldFrom, "-w/d.jsonl", "D")
	dst := convFile(t, m, ws, foldTo, "-w/x.jsonl", "X")
	dst = filepath.Join(filepath.Dir(dst), "d.jsonl")
	if err := os.Link(src, dst); err != nil {
		t.Fatal(err)
	}
	if err := m.FoldConversations(context.Background(), ws, foldFrom, foldTo, "p"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(src); !errors.Is(err, os.ErrNotExist) || readOr(dst) != "D" {
		t.Fatalf("old name: %v, new name %q", err, readOr(dst))
	}
}

// What can never move is said once and pauses the usage data at most once, until
// something about it changes.
func TestFoldDoesNotPauseForWhatCannotMove(t *testing.T) {
	block := map[string]func(t *testing.T, to string){
		"a file at the workspace folder": func(t *testing.T, to string) {
			if err := os.WriteFile(filepath.Join(to, "-w"), nil, 0o600); err != nil {
				t.Fatal(err)
			}
		},
		"a link at the workspace folder": func(t *testing.T, to string) {
			if err := os.Symlink("-elsewhere", filepath.Join(to, "-w")); err != nil {
				t.Fatal(err)
			}
		},
		"a workspace folder that takes nothing": func(t *testing.T, to string) {
			if err := os.Mkdir(filepath.Join(to, "-w"), 0o500); err != nil {
				t.Fatal(err)
			}
		},
	}
	for name, plant := range block {
		t.Run(name, func(t *testing.T) {
			if os.Getuid() == 0 && strings.Contains(name, "takes nothing") {
				t.Skip("root writes anywhere")
			}
			var logged strings.Builder
			log.SetOutput(&logged)
			defer log.SetOutput(os.Stderr)
			m := newTestManager(t)
			ws := realTemp(t)
			pauses := countPauses(m)
			src := convFile(t, m, ws, foldFrom, "-w/d.jsonl", "D")
			to := filepath.Dir(filepath.Dir(convFile(t, m, ws, foldTo, "-own/b.jsonl", "B")))
			plant(t, to)
			for range 3 {
				if err := m.FoldConversations(context.Background(), ws, foldFrom, foldTo, "p"); err != nil {
					t.Fatal(err)
				}
			}
			if *pauses > 1 || readOr(src) != "D" {
				t.Errorf("%d pauses, chat %q", *pauses, readOr(src))
			}
			if n := strings.Count(logged.String(), "cannot move"); n != 1 {
				t.Errorf("said %d times:\n%s", n, logged.String())
			}
			// The way is free: the next spawn moves it.
			if err := os.Chmod(filepath.Join(to, "-w"), 0o700); err != nil && !strings.Contains(name, "link") {
				t.Fatal(err)
			}
			if !strings.Contains(name, "takes nothing") {
				if err := os.Remove(filepath.Join(to, "-w")); err != nil {
					t.Fatal(err)
				}
			}
			if err := m.FoldConversations(context.Background(), ws, foldFrom, foldTo, "p"); err != nil {
				t.Fatal(err)
			}
			if got := readOr(filepath.Join(to, "-w/d.jsonl")); got != "D" {
				t.Errorf("once it can move: %q", got)
			}
		})
	}
}

// The look before the pause reads no more entries than the pass would.
func TestFoldLookIsCapped(t *testing.T) {
	defer func(n int) { maxAdoptEntries = n }(maxAdoptEntries)
	maxAdoptEntries = 20
	m := newTestManager(t)
	ws := realTemp(t)
	pauses := countPauses(m)
	var logged strings.Builder
	log.SetOutput(&logged)
	defer log.SetOutput(os.Stderr)
	for i := range 60 {
		convFile(t, m, ws, foldFrom, fmt.Sprintf("-w/n%02d.txt", i), "x")
	}
	for range 2 {
		if err := m.FoldConversations(context.Background(), ws, foldFrom, foldTo, "p"); err != nil {
			t.Fatal(err)
		}
	}
	if n := strings.Count(logged.String(), "more than 20 entries"); *pauses != 0 || n != 1 {
		t.Errorf("%d pauses, said %d times:\n%s", *pauses, n, logged.String())
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := m.FoldConversations(ctx, ws, foldFrom, foldTo, "p"); !errors.Is(err, context.Canceled) {
		t.Errorf("an ended ctx: %v", err)
	}
}

// The deadline holds for the moves too: opMu and the pause are held meanwhile.
func TestFoldStopsAtTheDeadline(t *testing.T) {
	defer func(d time.Duration) { foldWait = d }(foldWait)
	foldWait = 500 * time.Millisecond
	m := newTestManager(t)
	ws := realTemp(t)
	m.SetPause(func(_ context.Context, fn func(func(from, to string) error) error) error {
		return fn(func(_, _ string) error { time.Sleep(100 * time.Millisecond); return nil })
	})
	var from string
	for i := range 12 {
		from = filepath.Dir(convFile(t, m, ws, foldFrom, fmt.Sprintf("-w/c%02d.jsonl", i), "C"))
	}
	left := func() int { e, _ := os.ReadDir(from); return len(e) }
	if err := m.FoldConversations(context.Background(), ws, foldFrom, foldTo, "p"); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v", err)
	}
	if n := left(); n == 0 || n == 12 {
		t.Fatalf("%d chats left, want some", n)
	}
	foldWait = 10 * time.Second
	if err := m.FoldConversations(context.Background(), ws, foldFrom, foldTo, "p"); err != nil || left() != 0 {
		t.Fatalf("the next spawn: %v, %d left", err, left())
	}
}

// A move that failed for a passing reason (a full disk; here the file was away)
// is tried again, though nothing the look sees has changed.
func TestFoldTriesAgainAfterAPassingFailure(t *testing.T) {
	m := newTestManager(t)
	ws := realTemp(t)
	src := convFile(t, m, ws, foldFrom, "-w/d.jsonl", "D")
	convFile(t, m, ws, foldTo, "-w/b.jsonl", "B")
	away := true
	m.SetPause(func(_ context.Context, fn func(func(from, to string) error) error) error {
		return fn(func(from, _ string) error {
			if away {
				return os.Rename(from, from+".away")
			}
			return nil
		})
	})
	if err := m.FoldConversations(context.Background(), ws, foldFrom, foldTo, "p"); err == nil {
		t.Fatal("a failed move is no error")
	}
	away = false
	if err := os.Rename(src+".away", src); err != nil {
		t.Fatal(err)
	}
	if err := m.FoldConversations(context.Background(), ws, foldFrom, foldTo, "p"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(src); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the chat did not move the second time: %v", err)
	}
}

// A chat is its file and the folder beside it. Neither the deadline nor the cap
// leaves one of them behind: the next session makes a new one of the same name,
// and the old one could never follow.
func TestFoldMovesAChatWhole(t *testing.T) {
	const chats = 12
	for name, limit := range map[string]func(){
		"the deadline": func() { foldWait = 500 * time.Millisecond },
		"the cap":      func() { maxAdoptEntries = 14 },
	} {
		t.Run(name, func(t *testing.T) {
			defer func(d time.Duration, n int) { foldWait, maxAdoptEntries = d, n }(foldWait, maxAdoptEntries)
			limit()
			m := newTestManager(t)
			ws := realTemp(t)
			m.SetPause(func(_ context.Context, fn func(func(from, to string) error) error) error {
				return fn(func(_, _ string) error {
					if maxAdoptEntries > 14 {
						time.Sleep(60 * time.Millisecond)
					}
					return nil
				})
			})
			var from string
			for i := range chats {
				convFile(t, m, ws, foldFrom, fmt.Sprintf("-w/c%02d/subagents/a.jsonl", i), "S")
				from = filepath.Dir(convFile(t, m, ws, foldFrom, fmt.Sprintf("-w/c%02d.jsonl", i), "C"))
			}
			if err := m.FoldConversations(context.Background(), ws, foldFrom, foldTo, "p"); err == nil {
				t.Fatal("the fold was not stopped")
			}
			moved := 0
			for i := range chats {
				p := filepath.Join(from, fmt.Sprintf("c%02d", i))
				_, dirErr := os.Lstat(p)
				_, fileErr := os.Lstat(p + ".jsonl")
				if (dirErr == nil) != (fileErr == nil) {
					t.Errorf("c%02d is split: folder %v, file %v", i, dirErr, fileErr)
				}
				if fileErr != nil {
					moved++
				}
			}
			if moved == 0 || moved == chats {
				t.Errorf("%d chats moved, want some", moved)
			}
		})
	}
}

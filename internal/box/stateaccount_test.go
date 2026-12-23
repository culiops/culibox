package box

import (
	"context"
	"errors"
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

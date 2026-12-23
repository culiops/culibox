package analytics

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"
)

// linkService is a service over a home and a data dir, with the config roots a
// default install has.
func linkService(t *testing.T, extra ...string) (svc *Service, home, data string) {
	t.Helper()
	home, data = t.TempDir(), t.TempDir()
	svc, err := New(filepath.Join(t.TempDir(), "a.db"), append(DefaultRoots(home, data), extra...), time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { svc.Close() })
	svc.SetHome(home)
	svc.SetBoxState(filepath.Join(data, "boxstate"))
	return svc, home, data
}

func linkTo(t *testing.T, target, at string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(at), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, at); err != nil {
		t.Fatal(err)
	}
}

// The person's own ~/.claude/projects may be a link: its transcripts count,
// under the path as spelled.
func TestIngestOwnLinkedProjects(t *testing.T) {
	svc, home, _ := linkService(t)
	real := t.TempDir()
	writeFile(t, filepath.Join(real, "-p", "S1.jsonl"), line1+line2)
	own := filepath.Join(home, ".claude", "projects")
	linkTo(t, real, own)
	for range 2 {
		if _, err := svc.Ingest(); err != nil {
			t.Fatal(err)
		}
	}
	wantUsage(t, svc, 100, 20)
	if got := ingestPaths(t, svc.store); len(got) != 1 || got[0] != filepath.Join(own, "-p", "S1.jsonl") {
		t.Fatalf("keys = %q", got)
	}
}

// A link at the root of an account's or a box's transcripts is not followed.
func TestIngestOtherLinkedRootsStayUnread(t *testing.T) {
	svc, _, data := linkService(t)
	real := t.TempDir()
	writeFile(t, filepath.Join(real, "-p", "S1.jsonl"), line1+line2)
	linkTo(t, real, filepath.Join(data, "accounts", "work", "claude", "projects"))
	linkTo(t, real, filepath.Join(data, "boxstate", "ab-box-1", ".claude", "projects"))
	linkTo(t, real, filepath.Join(data, "boxstate", ".conversations", "k"))
	if _, err := svc.Ingest(); err != nil {
		t.Fatal(err)
	}
	wantUsage(t, svc, 0, 0)
}

// The own link leads to transcripts another root reads: they count once. A
// link to what a box writes is not followed at all.
func TestIngestOwnLinkIntoAnotherRoot(t *testing.T) {
	for name, target := range map[string]func(data, custom string) string{
		"account": func(data, _ string) string { return filepath.Join(data, "accounts", "work", "claude", "projects") },
		"box":     func(data, _ string) string { return filepath.Join(data, "boxstate", "ab-box-1", ".claude", "projects") },
		"config":  func(_, custom string) string { return custom },
	} {
		t.Run(name, func(t *testing.T) {
			custom := t.TempDir()
			svc, home, data := linkService(t, custom)
			real := target(data, custom)
			writeFile(t, filepath.Join(real, "-p", "S1.jsonl"), line1+line2)
			linkTo(t, real, filepath.Join(home, ".claude", "projects"))
			for range 2 {
				if _, err := svc.Ingest(); err != nil {
					t.Fatal(err)
				}
			}
			wantUsage(t, svc, 100, 20)
		})
	}
}

// Only the config names the folder, and by its real path: ~/.claude itself is
// the link. The carry reaches the path the pass reads.
func TestPausedCarriesToTheSpellingRead(t *testing.T) {
	home, data, real := t.TempDir(), t.TempDir(), t.TempDir()
	svc, err := New(filepath.Join(t.TempDir(), "a.db"),
		[]string{filepath.Join(real, "projects"), filepath.Join(data, "accounts", "*", "claude", "projects")}, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	defer svc.Close()
	svc.SetHome(home)
	svc.SetBoxState(filepath.Join(data, "boxstate"))
	from := filepath.Join(data, "accounts", "claude-box", "claude", "projects", "-p", "S1.jsonl")
	writeFile(t, from, line1+line2)
	linkTo(t, real, filepath.Join(home, ".claude"))
	to := filepath.Join(home, ".claude", "projects", "-p", "S1.jsonl")
	if err := os.MkdirAll(filepath.Dir(to), 0o700); err != nil {
		t.Fatal(err)
	}
	pausedMove(t, svc, from, to)
	wantUsage(t, svc, 100, 20)
}

func pausedMove(t *testing.T, svc *Service, from, to string) {
	t.Helper()
	if _, err := svc.Ingest(); err != nil {
		t.Fatal(err)
	}
	err := svc.Paused(context.Background(), func(move func(from, to string) error) error {
		if err := move(from, to); err != nil {
			return err
		}
		return os.Rename(from, to)
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Ingest(); err != nil {
		t.Fatal(err)
	}
}

// A plain home: one row at the target, under the path as spelled.
func TestPausedPlainHomeWritesOneRow(t *testing.T) {
	svc, from, to := pausedFixture(t)
	pausedMove(t, svc, from, to)
	wantUsage(t, svc, 100, 20)
	got := ingestPaths(t, svc.store)
	if len(got) != 2 || !slices.Contains(got, from) || !slices.Contains(got, to) {
		t.Fatalf("rows = %q, want the old path and the new one", got)
	}
}

// What a followed link leads to may be written by anyone: one file cannot hold
// a pass for longer than a box's can.
func TestIngestOwnLinkIsCapped(t *testing.T) {
	old := boxMaxReadPerPass
	defer func() { boxMaxReadPerPass = old }()
	boxMaxReadPerPass = int64(len(line1) + 10)
	svc, home, _ := linkService(t)
	real := t.TempDir()
	writeFile(t, filepath.Join(real, "-p", "S1.jsonl"), line1+line1+line1)
	linkTo(t, real, filepath.Join(home, ".claude", "projects"))
	st, err := svc.Ingest()
	if err != nil {
		t.Fatal(err)
	}
	if st.BytesRead != int64(len(line1)) {
		t.Fatalf("read %d bytes in one pass, want %d", st.BytesRead, len(line1))
	}
}

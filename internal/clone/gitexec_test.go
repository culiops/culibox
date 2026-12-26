package clone

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"
)

// errAfter is a writer that fails once n bytes went through.
type errAfter struct {
	n   int
	got int
}

var errEnough = errors.New("enough")

func (e *errAfter) Write(p []byte) (int, error) {
	e.got += len(p)
	if e.got >= e.n {
		return len(p), errEnough
	}
	return len(p), nil
}

// gitProcsWith counts live processes whose command line holds marker (Linux /proc).
func gitProcsWith(t *testing.T, marker string) int {
	t.Helper()
	ents, err := os.ReadDir("/proc")
	if err != nil {
		t.Skip("no /proc")
	}
	n := 0
	for _, e := range ents {
		b, err := os.ReadFile(filepath.Join("/proc", e.Name(), "cmdline"))
		if err == nil && bytes.Contains(b, []byte(marker)) {
			n++
		}
	}
	return n
}

func TestExecGitStreamStopsOnWriterError(t *testing.T) {
	g, err := NewExecGit()
	if err != nil {
		t.Skip("no git on PATH")
	}
	dir := t.TempDir()
	fixtureGit(t, dir, "init", "-q")
	if err := os.WriteFile(filepath.Join(dir, "big"), bytes.Repeat([]byte("x"), 1<<20), 0o644); err != nil {
		t.Fatal(err)
	}
	id := strings.TrimSpace(string(mustRun(t, g, dir, "hash-object", "-w", "big")))
	// 50 MiB of output into a writer that gives up after 10 bytes: git must
	// not be left writing into a pipe nobody reads.
	in := strings.NewReader(strings.Repeat(id+"\n", 50))
	marker := fmt.Sprintf("user.name=stream-marker-%d", time.Now().UnixNano())
	start := time.Now()
	err = g.Stream(context.Background(), dir, CleanEnv(), in, &errAfter{n: 10}, hardened("-c", marker, "cat-file", "--batch")...)
	if !errors.Is(err, errEnough) {
		t.Fatalf("err = %v, want the writer's error", err)
	}
	if d := time.Since(start); d > 5*time.Second {
		t.Errorf("Stream took %s to stop", d)
	}
	if n := gitProcsWith(t, marker); n != 0 {
		t.Errorf("%d git process(es) left running", n)
	}
}

// panicAfter is a writer that panics once n bytes went through, as a parser
// would on hostile bytes. os/exec calls it on its own copy goroutine.
type panicAfter struct{ n, got int }

func (p *panicAfter) Write(b []byte) (int, error) {
	p.got += len(b)
	if p.got >= p.n {
		panic("hostile bytes")
	}
	return len(b), nil
}

// The writer runs on os/exec's goroutine, not the caller's: a panic in it must
// come back as an error that stops git, never crash the process.
func TestExecGitStreamTurnsAWriterPanicIntoAnError(t *testing.T) {
	g, err := NewExecGit()
	if err != nil {
		t.Skip("no git on PATH")
	}
	dir := t.TempDir()
	fixtureGit(t, dir, "init", "-q")
	if err := os.WriteFile(filepath.Join(dir, "big"), bytes.Repeat([]byte("x"), 1<<20), 0o644); err != nil {
		t.Fatal(err)
	}
	id := strings.TrimSpace(string(mustRun(t, g, dir, "hash-object", "-w", "big")))
	in := strings.NewReader(strings.Repeat(id+"\n", 50))
	marker := fmt.Sprintf("user.name=panic-marker-%d", time.Now().UnixNano())
	start := time.Now()
	err = g.Stream(context.Background(), dir, CleanEnv(), in, &panicAfter{n: 10}, hardened("-c", marker, "cat-file", "--batch")...)
	if !errors.Is(err, errWriterPanicked) {
		t.Fatalf("err = %v, want errWriterPanicked", err)
	}
	if d := time.Since(start); d > 5*time.Second {
		t.Errorf("Stream took %s to stop", d)
	}
	if n := gitProcsWith(t, marker); n != 0 {
		t.Errorf("%d git process(es) left running", n)
	}
}

func TestExecGitStreamDeliversOutputAndStderr(t *testing.T) {
	t.Parallel()
	g, err := NewExecGit()
	if err != nil {
		t.Skip("no git on PATH")
	}
	dir := t.TempDir()
	fixtureGit(t, dir, "init", "-q")
	var out bytes.Buffer
	if err := g.Stream(context.Background(), dir, CleanEnv(), strings.NewReader("nonexistent\n"), &out, "cat-file", "--batch-check"); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "missing") {
		t.Errorf("out = %q", out.String())
	}
	err = g.Stream(context.Background(), dir, CleanEnv(), nil, &out, "cat-file", "-p", "deadbeef")
	if err == nil || !strings.Contains(err.Error(), "git cat-file") {
		t.Errorf("err = %v, want a git failure naming the subcommand", err)
	}
	if _, ok := exitCode(err); !ok {
		t.Errorf("exit status not reachable with errors.As: %v", err)
	}
}

func TestExecGitStreamHonoursContext(t *testing.T) {
	t.Parallel()
	g, err := NewExecGit()
	if err != nil {
		t.Skip("no git on PATH")
	}
	dir := t.TempDir()
	fixtureGit(t, dir, "init", "-q")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := g.Stream(ctx, dir, CleanEnv(), nil, &bytes.Buffer{}, "status"); err == nil {
		t.Error("a cancelled context ran git")
	}
}

func mustRun(t *testing.T, g ExecGit, dir string, args ...string) []byte {
	t.Helper()
	out, err := g.Run(context.Background(), dir, CleanEnv(), args...)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// pidsWith lists live processes whose command line holds marker (Linux /proc).
func pidsWith(marker string) []int {
	var pids []int
	ents, _ := os.ReadDir("/proc")
	for _, e := range ents {
		var pid int
		if _, err := fmt.Sscanf(e.Name(), "%d", &pid); err != nil {
			continue
		}
		b, err := os.ReadFile(filepath.Join("/proc", e.Name(), "cmdline"))
		if err == nil && bytes.Contains(b, []byte(marker)) {
			pids = append(pids, pid)
		}
	}
	return pids
}

// With OwnGroup nothing git started outlives the call: not when the context
// ends while a child runs, and not when git exits cleanly and leaves a child
// behind. The child here is a shell an alias starts; in the Library fetch it
// is index-pack or a transport helper.
func TestExecGitOwnGroupLeavesNothing(t *testing.T) {
	g, err := NewExecGit()
	if err != nil {
		t.Skip("no git on PATH")
	}
	if _, err := os.Stat("/proc/self/cmdline"); err != nil {
		t.Skip("no /proc: the group kill is the same syscall on macOS, but this check reads /proc")
	}
	g.OwnGroup = true
	calls := map[string]func(ctx context.Context, args ...string) error{
		"Run": func(ctx context.Context, args ...string) error {
			_, err := g.Run(ctx, t.TempDir(), CleanEnv(), args...)
			return err
		},
		"Stream": func(ctx context.Context, args ...string) error {
			return g.Stream(ctx, t.TempDir(), CleanEnv(), nil, io.Discard, args...)
		},
	}
	for name, call := range calls {
		for i, tc := range []struct {
			what, alias string
			timeout     time.Duration
		}{
			{"the context ends", "!sleep %s >/dev/null 2>&1; :", 300 * time.Millisecond},
			{"git exits and leaves a child", "!(sleep %s >/dev/null 2>&1 &); exit 0", time.Minute},
		} {
			t.Run(name+"/"+tc.what, func(t *testing.T) {
				secs := fmt.Sprintf("%d%d%d", 3000+i, os.Getpid(), len(name))
				t.Cleanup(func() {
					for _, pid := range pidsWith(secs) {
						syscall.Kill(pid, syscall.SIGKILL) // only this test's own sleeps
					}
				})
				ctx, cancel := context.WithTimeout(context.Background(), tc.timeout)
				defer cancel()
				call(ctx, "-c", "alias.x="+fmt.Sprintf(tc.alias, secs), "x")
				deadline := time.Now().Add(2 * time.Second)
				for len(pidsWith(secs)) > 0 && time.Now().Before(deadline) {
					time.Sleep(20 * time.Millisecond)
				}
				if left := pidsWith(secs); len(left) > 0 {
					t.Fatalf("processes %v that git started outlived the call", left)
				}
			})
		}
	}
}

// A group Cancel for a git that has already exited says so
// (os.ErrProcessDone, as the standard library's own Cancel does), so Wait
// never reports the context's error for a git that finished on its own.
func TestOwnGroupCancelAfterExitIsProcessDone(t *testing.T) {
	t.Parallel()
	g, err := NewExecGit()
	if err != nil {
		t.Skip("no git on PATH")
	}
	cmd := exec.CommandContext(context.Background(), g.Bin, "--version")
	cmd.Env = CleanEnv()
	ownGroup(cmd)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	if _, err := cmd.Process.Wait(); err != nil { // reaped: the group is gone
		t.Fatal(err)
	}
	if err := cmd.Cancel(); !errors.Is(err, os.ErrProcessDone) {
		t.Fatalf("Cancel after exit = %v, want os.ErrProcessDone", err)
	}
}

// An error names the git subcommand, not the "-c" of the hardening pairs in
// front of it, for Run and for Stream.
func TestExecGitErrorNamesTheSubcommand(t *testing.T) {
	t.Parallel()
	g := ExecGit{Bin: "git"}
	if p, err := exec.LookPath("git"); err != nil {
		t.Skip("no git")
	} else {
		g.Bin = p
	}
	_, err := g.Run(context.Background(), t.TempDir(), CleanEnv(), "-c", "core.fsmonitor=false", "-c", "a.b=c", "nosuch-subcommand")
	if err == nil || !strings.HasPrefix(err.Error(), "git nosuch-subcommand: ") {
		t.Errorf("Run error = %v", err)
	}
	err = g.Stream(context.Background(), t.TempDir(), CleanEnv(), nil, io.Discard, "-c", "a.b=c", "nosuch-subcommand")
	if err == nil || !strings.HasPrefix(err.Error(), "git nosuch-subcommand: ") {
		t.Errorf("Stream error = %v", err)
	}
	for args, want := range map[string]string{"": "", "status": "status", "-c a=b log": "log", "-c a=b -c c=d merge x": "merge", "-c": "-c"} {
		if got := gitSubcommand(strings.Fields(args)); got != want {
			t.Errorf("gitSubcommand(%q) = %q, want %q", args, got, want)
		}
	}
}


func TestCleanEnvFixesIdentity(t *testing.T) {
	t.Parallel()
	for _, want := range []string{"GIT_AUTHOR_NAME=CuliBox", "GIT_AUTHOR_EMAIL=culibox@localhost",
		"GIT_COMMITTER_NAME=CuliBox", "GIT_COMMITTER_EMAIL=culibox@localhost"} {
		if !slices.Contains(CleanEnv(), want) {
			t.Errorf("CleanEnv lacks %s", want)
		}
	}
	of := makeOf(t, true)
	fixtureGit(t, of, "config", "user.name", "FromTheRepo")
	g := newRec(t)
	if _, err := g.Run(context.Background(), of, CleanEnv(), hardened("update-ref", "--create-reflog", "refs/heads/box/x", "HEAD")...); err != nil {
		t.Fatal(err)
	}
	log, err := os.ReadFile(filepath.Join(of, ".git", "logs", "refs", "heads", "box", "x"))
	if err != nil {
		t.Fatal(err)
	}
	if s := string(log); !strings.Contains(s, " CuliBox <culibox@localhost> ") || strings.Contains(s, "FromTheRepo") {
		t.Fatalf("reflog line = %q", s)
	}
}

package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode"

	"github.com/culiops/culibox/internal/web"
)

// fakeStart is a start whose child ends when release is closed, with exit
// error err, after writing out to the job's writer.
func fakeStart(out string, release chan struct{}, err error) func(io.Writer) (func() error, error) {
	return func(w io.Writer) (func() error, error) {
		_, _ = io.WriteString(w, out)
		return func() error {
			if release != nil {
				<-release
			}
			return err
		}, nil
	}
}

// settle waits until the job is no longer running.
func settle(t *testing.T, j *boxSetupJobs) web.BoxSetupJob {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if got, ok := j.Status(); ok && got.State != "running" {
			return got
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatal("the job never ended")
	return web.BoxSetupJob{}
}

func TestBoxSetupJobsOneAtATime(t *testing.T) {
	release := make(chan struct{})
	j := newBoxSetupJobs(fakeStart("", release, nil), time.Now)
	first, err := j.Start()
	if err != nil || first.State != "running" || first.ID != 1 {
		t.Fatalf("first = %+v, %v", first, err)
	}
	if _, err := j.Start(); !errors.Is(err, web.ErrSetupRunning) {
		t.Fatalf("second Start while running: %v, want ErrSetupRunning", err)
	}
	close(release)
	if got := settle(t, j); got.State != "done" || got.ID != 1 {
		t.Fatalf("after the child exits: %+v", got)
	}
	next, err := j.Start()
	if err != nil || next.ID != 2 {
		t.Fatalf("after done: %+v, %v, want a new job with ID 2", next, err)
	}
}

func TestBoxSetupConcurrentStartsRunOne(t *testing.T) {
	release := make(chan struct{})
	var mu sync.Mutex
	starts := 0
	j := newBoxSetupJobs(func(w io.Writer) (func() error, error) {
		mu.Lock()
		starts++
		mu.Unlock()
		return func() error { <-release; return nil }, nil
	}, time.Now)
	var wg sync.WaitGroup
	var ok, busy int32
	var cm sync.Mutex
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := j.Start()
			cm.Lock()
			defer cm.Unlock()
			if err == nil {
				ok++
			} else if errors.Is(err, web.ErrSetupRunning) {
				busy++
			}
		}()
	}
	wg.Wait()
	close(release)
	settle(t, j)
	mu.Lock()
	defer mu.Unlock()
	if ok != 1 || busy != 15 || starts != 1 {
		t.Fatalf("ok=%d busy=%d starts=%d, want 1, 15, 1", ok, busy, starts)
	}
}

func TestBoxSetupJobDone(t *testing.T) {
	j := newBoxSetupJobs(fakeStart("PASS image: x is current\nPASS vm: ok\n", nil, nil), time.Now)
	if _, err := j.Start(); err != nil {
		t.Fatal(err)
	}
	got := settle(t, j)
	if got.State != "done" || got.Error != "" || got.Command != "" {
		t.Fatalf("done job = %+v", got)
	}
	if len(got.Lines) != 2 || got.Lines[1] != "PASS vm: ok" {
		t.Fatalf("lines = %q", got.Lines)
	}
}

func TestBoxSetupJobFailed(t *testing.T) {
	out := "PASS vm: ok\nFAIL image: pull failed\nWARN disk: low\n"
	j := newBoxSetupJobs(fakeStart(out, nil, errors.New("exit status 1")), time.Now)
	if _, err := j.Start(); err != nil {
		t.Fatal(err)
	}
	got := settle(t, j)
	if got.State != "failed" || got.Error != "FAIL image: pull failed" || got.Command != "culibox box setup" {
		t.Fatalf("failed job = %+v", got)
	}
	// No FAIL line: the exit error is the message.
	j = newBoxSetupJobs(fakeStart("PASS vm: ok\n", nil, errors.New("exit status 3")), time.Now)
	if _, err := j.Start(); err != nil {
		t.Fatal(err)
	}
	got = settle(t, j)
	if got.State != "failed" || got.Error != "box setup stopped (exit status 3)" || got.Command != "culibox box setup" {
		t.Fatalf("failed job without a FAIL line = %+v", got)
	}
}

func TestBoxSetupFailLineSurvivesTheTailCut(t *testing.T) {
	var b strings.Builder
	b.WriteString("FAIL image: boom\n")
	for i := 0; i < 100; i++ {
		fmt.Fprintf(&b, "PASS step %d\n", i)
	}
	j := newBoxSetupJobs(fakeStart(b.String(), nil, errors.New("exit status 1")), time.Now)
	if _, err := j.Start(); err != nil {
		t.Fatal(err)
	}
	if got := settle(t, j); got.Error != "FAIL image: boom" {
		t.Fatalf("error = %q, want the FAIL line even after it left the 40-line tail", got.Error)
	}
}

func TestBoxSetupStartError(t *testing.T) {
	j := newBoxSetupJobs(func(io.Writer) (func() error, error) {
		return nil, errors.New("fork/exec /nope: no such file or directory")
	}, time.Now)
	if _, err := j.Start(); err != nil {
		t.Fatalf("Start returns the running job even when the exec fails: %v", err)
	}
	got := settle(t, j)
	if got.State != "failed" || !strings.HasPrefix(got.Error, "box setup stopped (") || got.Command != "culibox box setup" {
		t.Fatalf("start error job = %+v", got)
	}
	if _, err := j.Start(); err != nil {
		t.Fatalf("a failed job does not block the next: %v", err)
	}
}

func TestBoxSetupElapsed(t *testing.T) {
	now := time.UnixMilli(1_000_000)
	var mu sync.Mutex
	clock := func() time.Time { mu.Lock(); defer mu.Unlock(); return now }
	advance := func(d time.Duration) { mu.Lock(); now = now.Add(d); mu.Unlock() }
	release := make(chan struct{})
	j := newBoxSetupJobs(fakeStart("", release, nil), clock)
	first, _ := j.Start()
	if first.StartedMs != 1_000_000 {
		t.Fatalf("started_ms = %d", first.StartedMs)
	}
	advance(90 * time.Second)
	if got, _ := j.Status(); got.ElapsedMs != 90_000 {
		t.Fatalf("running elapsed = %d, want 90000 from the clock", got.ElapsedMs)
	}
	close(release)
	got := settle(t, j)
	advance(time.Hour)
	again, _ := j.Status()
	if again.ElapsedMs != got.ElapsedMs || got.ElapsedMs < 90_000 || got.ElapsedMs > 91_000 {
		t.Fatalf("a finished job's elapsed must freeze: %d then %d", got.ElapsedMs, again.ElapsedMs)
	}
}

func TestBoxSetupStatusBeforeAnyJob(t *testing.T) {
	j := newBoxSetupJobs(fakeStart("", nil, nil), time.Now)
	if _, ok := j.Status(); ok {
		t.Fatal("Status before any job must report none")
	}
}

func TestBoxSetupTailBounds(t *testing.T) {
	long := strings.Repeat("é", 10_000) // 10 kB+ line
	var b strings.Builder
	b.WriteString("\x1b[31mred\x1b[0m text\n")          // colour
	b.WriteString("pull 10%\rpull 50%\rpull 100%\n")    // \r progress
	b.WriteString("a\x00b\x07c\x7fd\te\n")              // control characters
	b.WriteString("\x1b]0;window title\x07after osc\n") // OSC
	b.WriteString("\x1b[2K\x1b[1Gclear line\n")         // erase codes
	b.WriteString("<img src=x onerror=alert(1)>\n")     // markup is kept as text
	b.WriteString(long + "\n")
	b.WriteString("crlf line\r\n\r\n")
	j := newBoxSetupJobs(fakeStart(b.String(), nil, nil), time.Now)
	if _, err := j.Start(); err != nil {
		t.Fatal(err)
	}
	got := settle(t, j).Lines
	want := []string{"red text", "pull 10%", "pull 50%", "pull 100%", "abcd e", "after osc", "clear line",
		"<img src=x onerror=alert(1)>", strings.Repeat("é", 240), "crlf line"}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("lines =\n%q\nwant\n%q", got, want)
	}
	for _, l := range got {
		for _, r := range l {
			if unicode.IsControl(r) {
				t.Fatalf("control rune %U survived in %q", r, l)
			}
		}
	}
}

func TestBoxSetupTailKeepsLast40(t *testing.T) {
	var b strings.Builder
	for i := 0; i < 500; i++ {
		fmt.Fprintf(&b, "line %d\n", i)
	}
	j := newBoxSetupJobs(fakeStart(b.String(), nil, nil), time.Now)
	if _, err := j.Start(); err != nil {
		t.Fatal(err)
	}
	got := settle(t, j).Lines
	if len(got) != 40 || got[0] != "line 460" || got[39] != "line 499" {
		t.Fatalf("got %d lines, first %q last %q", len(got), got[0], got[len(got)-1])
	}
}

// Escapes, multi-byte runes and lines split across Write calls must come out
// the same as in one piece, and a line never ended by the child still shows.
func TestBoxSetupTailSplitWrites(t *testing.T) {
	text := "\x1b[1;31mré\x1b[0md\nlast without newline é"
	for cut := 0; cut <= len(text); cut++ {
		tl := newLineTail()
		_, _ = tl.Write([]byte(text[:cut]))
		_, _ = tl.Write([]byte(text[cut:]))
		tl.Flush()
		got := tl.Lines()
		if len(got) != 2 || got[0] != "réd" || got[1] != "last without newline é" {
			t.Fatalf("cut at %d: %q", cut, got)
		}
	}
}

func TestBoxSetupTailUnterminatedEscape(t *testing.T) {
	tl := newLineTail()
	_, _ = tl.Write([]byte("one\n\x1b]0;never ended\ntwo\n\x1b[31"))
	tl.Flush()
	if got := tl.Lines(); fmt.Sprint(got) != "[one two]" {
		t.Fatalf("lines = %q", got)
	}
}

func TestBoxSetupCommandArgs(t *testing.T) {
	self := "/opt/culibox/culibox"
	if got := setupCommand(self, ""); fmt.Sprint(got) != fmt.Sprint([]string{self, "box", "setup"}) {
		t.Fatalf("implicit config: %q", got)
	}
	cfg := "/home/u/.config/culibox/my config.json"
	got := setupCommand(self, cfg)
	if fmt.Sprint(got) != fmt.Sprint([]string{self, "box", "setup", "-config", cfg}) {
		t.Fatalf("explicit config: %q", got)
	}
	// The argv must parse, as the CLI parses it, to exactly `box setup` on
	// that config and nothing else (no -force, -rebuild, -recreate, prune).
	args, err := parseArgs(got[1:])
	if err != nil {
		t.Fatalf("parseArgs(%q): %v", got[1:], err)
	}
	want := cliArgs{Cmd: "box", Sub: "setup", ConfigPath: cfg, ConfigSet: true}
	if args != want {
		t.Fatalf("parsed %+v, want %+v", args, want)
	}
	args, err = parseArgs(setupCommand(self, "")[1:])
	if err != nil || args != (cliArgs{Cmd: "box", Sub: "setup"}) {
		t.Fatalf("implicit parse: %+v, %v", args, err)
	}
	// The other order is not what the parser takes: -config first is a serve.
	if a, err := parseArgs([]string{"-config", cfg, "box", "setup"}); err == nil && a.Cmd == "box" {
		t.Fatal("the parser now accepts -config before the subcommand; setupCommand may use either order")
	}
}

// The real start, aimed at a stub script standing in for the binary (never
// culibox box setup): the argv is the one setupCommand builds, stdout and stderr
// reach the tail, stdin is empty, the exit status is the job's, and a missing
// binary fails at start.
func TestBoxSetupExecStart(t *testing.T) {
	dir := t.TempDir()
	stub := filepath.Join(dir, "culibox")
	script := "#!/bin/sh\necho \"args: $*\"\necho oops >&2\ncat\nexit 3\n"
	if err := os.WriteFile(stub, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	j := newBoxSetupJobs(execSetupStart(stub, "/abs/c.json"), time.Now)
	if _, err := j.Start(); err != nil {
		t.Fatal(err)
	}
	got := settle(t, j)
	if got.State != "failed" || got.Error != "box setup stopped (exit status 3)" {
		t.Fatalf("job = %+v", got)
	}
	if fmt.Sprint(got.Lines) != "[args: box setup -config /abs/c.json oops]" && fmt.Sprint(got.Lines) != "[oops args: box setup -config /abs/c.json]" {
		t.Fatalf("lines = %q", got.Lines)
	}
	if _, err := execSetupStart(filepath.Join(dir, "missing"), "")(io.Discard); err == nil {
		t.Fatal("a missing binary must fail to start")
	}
	j = newBoxSetupJobs(execSetupStart(filepath.Join(dir, "missing"), ""), time.Now)
	_, _ = j.Start()
	if got := settle(t, j); got.State != "failed" || !strings.HasPrefix(got.Error, "box setup stopped (") {
		t.Fatalf("missing binary job = %+v", got)
	}
}

func TestBoxSetupHookNeedsTheBoxLayer(t *testing.T) {
	if got := boxSetupHook(nil, ""); got != nil {
		t.Fatalf("no layer: got %v, want nil so the route does not exist", got)
	}
	if explicitConfigPath("/x/c.json", false) != "" || explicitConfigPath("/x/c.json", true) != "/x/c.json" {
		t.Fatal("explicitConfigPath")
	}
}

package main

import (
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
	"unicode"

	"github.com/culiops/culibox/internal/web"
)

// fakeStart is a start whose child ends when release is closed, with exit
// error err, after writing out to the log file the job gave it.
func fakeStart(out string, release chan struct{}, err error) func(*os.File) (func() error, error) {
	return func(f *os.File) (func() error, error) {
		_, _ = io.WriteString(f, out)
		return func() error {
			if release != nil {
				<-release
			}
			return err
		}, nil
	}
}

// newJobs is newBoxSetupJobs with a log file in a fresh temp dir.
func newJobs(t *testing.T, start func(*os.File) (func() error, error), now func() time.Time) *boxSetupJobs {
	t.Helper()
	return newBoxSetupJobs(start, filepath.Join(t.TempDir(), "box-setup.log"), now)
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
	j := newJobs(t, fakeStart("", release, nil), time.Now)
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
	j := newJobs(t, func(*os.File) (func() error, error) {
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
	j := newJobs(t, fakeStart("PASS image: x is current\nPASS vm: ok\n", nil, nil), time.Now)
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
	j := newJobs(t, fakeStart(out, nil, errors.New("exit status 1")), time.Now)
	if _, err := j.Start(); err != nil {
		t.Fatal(err)
	}
	got := settle(t, j)
	if got.State != "failed" || got.Error != "FAIL image: pull failed" || got.Command != "culibox box setup" {
		t.Fatalf("failed job = %+v", got)
	}
	// No FAIL line: the last output line is the message.
	j = newJobs(t, fakeStart("PASS vm: ok\nsomething broke\n\n", nil, errors.New("exit status 3")), time.Now)
	if _, err := j.Start(); err != nil {
		t.Fatal(err)
	}
	got = settle(t, j)
	if got.State != "failed" || got.Error != "something broke" || got.Command != "culibox box setup" {
		t.Fatalf("failed job with only ordinary lines = %+v", got)
	}
	// No output at all: the exit error is the message.
	j = newJobs(t, fakeStart("", nil, errors.New("exit status 3")), time.Now)
	if _, err := j.Start(); err != nil {
		t.Fatal(err)
	}
	got = settle(t, j)
	if got.State != "failed" || got.Error != "box setup stopped (exit status 3)" || got.Command != "culibox box setup" {
		t.Fatalf("failed job without output = %+v", got)
	}
}

// The macOS refusals (boxcmd_vm.go noLiveBoxes, boxcmd_share.go) end with no FAIL
// line: the refusal is the job's Error, without the sentence that names -force,
// and the page's lines never carry a force flag. The log file keeps the CLI's words.
func TestBoxSetupRefusalIsTheErrorWithoutForce(t *testing.T) {
	cases := []struct{ out, want string }{
		{"running: dev /work/app\nrefusing: 1 box(es) running (idle boxes count; their sessions would end). Use -force.\n",
			"refusing: 1 box(es) running (idle boxes count; their sessions would end)."},
		{"refusing: the box VM reads as not running, so running boxes cannot be ruled out. Use -force.\n",
			"refusing: the box VM reads as not running, so running boxes cannot be ruled out."},
		{"PASS image: ok\nrefusing: x is busy. Use -recreate -force. Then retry.\n", "refusing: x is busy. Then retry."},
		{"FAIL vm: boom\nrefusing: later\n", "refusing: later"},
		{"refusing: first\nFAIL vm: last\nWARN after\n", "FAIL vm: last"},
	}
	for _, c := range cases {
		j := newJobs(t, fakeStart(c.out, nil, errors.New("exit status 1")), time.Now)
		if _, err := j.Start(); err != nil {
			t.Fatal(err)
		}
		got := settle(t, j)
		if got.State != "failed" || got.Error != c.want {
			t.Errorf("out %q: error = %q, want %q", c.out, got.Error, c.want)
		}
		for _, l := range append(got.Lines, got.Error) {
			if strings.Contains(l, "-force") || strings.Contains(l, "-recreate") {
				t.Errorf("out %q: the page got a force flag: %q", c.out, l)
			}
		}
	}
	// The log file keeps the exact words.
	out := "refusing: 1 box(es) running (idle boxes count; their sessions would end). Use -force.\n"
	j := newJobs(t, fakeStart(out, nil, errors.New("exit status 1")), time.Now)
	_, _ = j.Start()
	settle(t, j)
	if b, err := os.ReadFile(j.logPath); err != nil || string(b) != out {
		t.Fatalf("log file = %q, %v", b, err)
	}
}

// A lone 0x9b is the 8-bit CSI: it and its parameters go, as ESC [ and its
// parameters do; a letter whose UTF-8 form ends in 0x9b (ě = C4 9B) stays.
func TestBoxSetupTailEightBitCSI(t *testing.T) {
	cases := map[string]string{
		"a\x9b31mb":        "ab",
		"a\xc2\x9b31;1mb":  "ab",
		"a\x9b2Kb":         "ab",
		"černě\n":          "černě",
		"x\x9b31":          "x",
		"\x9b0m\x9b1mdone": "done",
	}
	for in, want := range cases {
		for cut := 0; cut <= len(in); cut++ {
			tl := newLineTail()
			_, _ = tl.Write([]byte(in[:cut]))
			_, _ = tl.Write([]byte(in[cut:]))
			tl.Flush()
			if got := tl.Lines(); len(got) != 1 || got[0] != want {
				t.Fatalf("%q cut at %d: %q, want [%s]", in, cut, got, want)
			}
		}
	}
}

func TestBoxSetupFailLineSurvivesTheTailCut(t *testing.T) {
	var b strings.Builder
	b.WriteString("FAIL image: boom\n")
	for i := 0; i < 100; i++ {
		fmt.Fprintf(&b, "PASS step %d\n", i)
	}
	j := newJobs(t, fakeStart(b.String(), nil, errors.New("exit status 1")), time.Now)
	if _, err := j.Start(); err != nil {
		t.Fatal(err)
	}
	if got := settle(t, j); got.Error != "FAIL image: boom" {
		t.Fatalf("error = %q, want the FAIL line even after it left the 40-line tail", got.Error)
	}
}

func TestBoxSetupStartError(t *testing.T) {
	j := newJobs(t, func(*os.File) (func() error, error) {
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
	j := newJobs(t, fakeStart("", release, nil), clock)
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
	j := newJobs(t, fakeStart("", nil, nil), time.Now)
	if _, ok := j.Status(); ok {
		t.Fatal("Status before any job must report none")
	}
}

func TestBoxSetupTailBounds(t *testing.T) {
	long := strings.Repeat("é", 5_000) // a 10 kB line, over the 4 KiB line cap, under the 16 KiB read
	var b strings.Builder
	b.WriteString("\x1b[31mred\x1b[0m text\n")          // colour
	b.WriteString("pull 10%\rpull 50%\rpull 100%\n")    // \r progress
	b.WriteString("a\x00b\x07c\x7fd\te\n")              // control characters
	b.WriteString("\x1b]0;window title\x07after osc\n") // OSC
	b.WriteString("\x1b[2K\x1b[1Gclear line\n")         // erase codes
	b.WriteString("<img src=x onerror=alert(1)>\n")     // markup is kept as text
	b.WriteString(long + "\n")
	b.WriteString("crlf line\r\n\r\n")
	j := newJobs(t, fakeStart(b.String(), nil, nil), time.Now)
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
	j := newJobs(t, fakeStart(b.String(), nil, nil), time.Now)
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
// reach the log file in order, stdin is empty, the exit status is the job's, and
// a missing binary fails at start. The stub writes its last line after a pause,
// when serve's copy of the descriptor is long closed: the child owns the file.
func TestBoxSetupExecStart(t *testing.T) {
	dir := t.TempDir()
	stub := filepath.Join(dir, "culibox")
	script := "#!/bin/sh\necho \"args: $*\"\necho oops >&2\ncat\nsleep 0.2\necho late\nexit 3\n"
	if err := os.WriteFile(stub, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	j := newJobs(t, execSetupStart(stub, "/abs/c.json"), time.Now)
	if _, err := j.Start(); err != nil {
		t.Fatal(err)
	}
	got := settle(t, j)
	if got.State != "failed" || got.Error != "late" {
		t.Fatalf("job = %+v", got)
	}
	if fmt.Sprint(got.Lines) != "[args: box setup -config /abs/c.json oops late]" {
		t.Fatalf("lines = %q", got.Lines)
	}
	f, err := os.CreateTemp(dir, "log")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := execSetupStart(filepath.Join(dir, "missing"), "")(f); err == nil {
		t.Fatal("a missing binary must fail to start")
	}
	j = newJobs(t, execSetupStart(filepath.Join(dir, "missing"), ""), time.Now)
	_, _ = j.Start()
	if got := settle(t, j); got.State != "failed" || !strings.HasPrefix(got.Error, "box setup stopped (") {
		t.Fatalf("missing binary job = %+v", got)
	}
}

// What keeps a page-started setup alive when serve stops: its own process group
// (a Ctrl-C or a group signal aimed at serve misses it) and a file for stdout and
// stderr (no pipe to break, so no SIGPIPE or EPIPE when serve exits).
func TestBoxSetupChildSurvivesServeExit(t *testing.T) {
	f, err := os.CreateTemp(t.TempDir(), "log")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	cmd := execSetupCmd("/opt/culibox/culibox", "/abs/c.json", f)
	if cmd.SysProcAttr == nil || !cmd.SysProcAttr.Setpgid {
		t.Fatalf("SysProcAttr = %+v, want Setpgid", cmd.SysProcAttr)
	}
	out, ok1 := cmd.Stdout.(*os.File)
	errf, ok2 := cmd.Stderr.(*os.File)
	if !ok1 || !ok2 || out != f || errf != f {
		t.Fatalf("Stdout %T and Stderr %T must both be the log *os.File itself, not a pipe", cmd.Stdout, cmd.Stderr)
	}
	if cmd.Stdin != nil {
		t.Fatalf("Stdin = %v, want nil (/dev/null)", cmd.Stdin)
	}
	if fmt.Sprint(cmd.Args) != "[/opt/culibox/culibox box setup -config /abs/c.json]" {
		t.Fatalf("args = %q", cmd.Args)
	}
}

// The log file: created 0600 at Start (a wider old file is narrowed), truncated
// for each job, holding the child's exact output; the page reads at most the last
// 16 KiB of it, and a file that is gone costs the lines, never the job.
func TestBoxSetupLogFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "box-setup.log")
	if err := os.WriteFile(path, []byte("old job\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	release := make(chan struct{})
	j := newBoxSetupJobs(fakeStart("new job\n", release, nil), path, time.Now)
	first, err := j.Start()
	if err != nil || len(first.Lines) != 0 {
		t.Fatalf("Start = %+v, %v: the old file's lines must not show", first, err)
	}
	fi, err := os.Stat(path)
	if err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("log file = %v, %v, want mode 0600", fi, err)
	}
	var running web.BoxSetupJob
	for end := time.Now().Add(5 * time.Second); time.Now().Before(end); time.Sleep(time.Millisecond) {
		if running, _ = j.Status(); len(running.Lines) > 0 {
			break
		}
	}
	if running.State != "running" || fmt.Sprint(running.Lines) != "[new job]" {
		t.Fatalf("running job = %+v, want the file's lines", running)
	}
	close(release)
	if got := settle(t, j); fmt.Sprint(got.Lines) != "[new job]" {
		t.Fatalf("done lines = %q", got.Lines)
	}
	if b, _ := os.ReadFile(path); string(b) != "new job\n" {
		t.Fatalf("log = %q, want only this job's output", b)
	}

	// A big log: the page sees the last lines only, from a whole line.
	var b strings.Builder
	for i := 0; i < 5000; i++ {
		fmt.Fprintf(&b, "line %d\n", i)
	}
	j = newBoxSetupJobs(fakeStart(b.String(), nil, nil), path, time.Now)
	_, _ = j.Start()
	got := settle(t, j).Lines
	if len(got) != 40 || got[39] != "line 4999" || got[0] != "line 4960" {
		t.Fatalf("big log: %d lines, first %q last %q", len(got), got[0], got[len(got)-1])
	}
	if fi, _ := os.Stat(path); fi.Size() <= logTailBytes {
		t.Fatalf("test log is only %d bytes, it must exceed the %d-byte read", fi.Size(), logTailBytes)
	}
	// The cut can fall inside a line: that partial first line is never shown.
	j = newBoxSetupJobs(fakeStart(strings.Repeat("x", logTailBytes+100)+"\nreal line\n", nil, nil), path, time.Now)
	_, _ = j.Start()
	if got := settle(t, j).Lines; fmt.Sprint(got) != "[real line]" {
		t.Fatalf("lines = %q", got)
	}

	// The file vanishes under a running job: no lines, and the job still ends done.
	j = newBoxSetupJobs(func(f *os.File) (func() error, error) {
		_, _ = io.WriteString(f, "gone soon\n")
		return func() error { return os.Remove(path) }, nil
	}, path, time.Now)
	_, _ = j.Start()
	if got := settle(t, j); got.State != "done" || len(got.Lines) != 0 || got.Lines == nil {
		t.Fatalf("file gone: %+v, want done with empty lines", got)
	}

	// The log cannot be created: the job fails at once, nothing starts.
	started := false
	j = newBoxSetupJobs(func(*os.File) (func() error, error) { started = true; return func() error { return nil }, nil },
		filepath.Join(dir, "no-such-dir", "box-setup.log"), time.Now)
	st, err := j.Start()
	if err != nil || st.State != "failed" || started || !strings.HasPrefix(st.Error, "box setup stopped (cannot write box-setup.log") {
		t.Fatalf("no log file: %+v, %v, started=%v", st, err, started)
	}
	if again, ok := j.Status(); !ok || again.State != "failed" {
		t.Fatalf("Status = %+v, %v", again, ok)
	}
}

// N1: the log is opened like the service log: never through a symlink, only a
// regular file. A symlink must not be truncated, chmodded or written through; a
// FIFO must not block Start (which holds the job lock); a device is refused; the
// tail read gives no lines for any of them. Each refusal starts nothing.
func TestBoxSetupLogOnlyOpensAsARegularFile(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "precious")
	if err := os.WriteFile(target, []byte("keep me\nsecret line\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "link.log")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	fifo := filepath.Join(dir, "fifo.log")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Fatal(err)
	}
	for name, path := range map[string]string{"symlink": link, "fifo": fifo, "device": os.DevNull} {
		started := false
		j := newBoxSetupJobs(func(*os.File) (func() error, error) { started = true; return func() error { return nil }, nil }, path, time.Now)
		done := make(chan web.BoxSetupJob, 1)
		go func() { st, _ := j.Start(); done <- st }()
		var st web.BoxSetupJob
		select {
		case st = <-done:
		case <-time.After(5 * time.Second):
			t.Fatalf("%s: Start blocked", name)
		}
		if st.State != "failed" || started || !strings.Contains(st.Error, "box-setup.log is not a regular file") || len(st.Lines) != 0 {
			t.Errorf("%s: %+v started=%v, want a refusal that names the problem and starts nothing", name, st, started)
		}
		if got, ok := j.Status(); !ok || got.State != "failed" || len(got.Lines) != 0 {
			t.Errorf("%s: Status = %+v, %v", name, got, ok)
		}
		if tl := readLogTail(path); len(tl.Lines()) != 0 {
			t.Errorf("%s: the tail read returned %q", name, tl.Lines())
		}
	}
	b, err := os.ReadFile(target)
	if err != nil || string(b) != "keep me\nsecret line\n" {
		t.Fatalf("the symlink target was written: %q, %v", b, err)
	}
	if fi, _ := os.Stat(target); fi.Mode().Perm() != 0o644 {
		t.Fatalf("the symlink target was chmodded to %v", fi.Mode().Perm())
	}
	// A regular file there still works.
	j := newBoxSetupJobs(fakeStart("ok\n", nil, nil), filepath.Join(dir, "regular.log"), time.Now)
	if _, err := j.Start(); err != nil {
		t.Fatal(err)
	}
	if got := settle(t, j); got.State != "done" || fmt.Sprint(got.Lines) != "[ok]" {
		t.Fatalf("regular file: %+v", got)
	}
}

// One line in service.log when a page-started setup begins and one when it ends.
func TestBoxSetupIsLogged(t *testing.T) {
	var mu sync.Mutex
	var buf strings.Builder
	log.SetOutput(writerFunc(func(p []byte) (int, error) { mu.Lock(); defer mu.Unlock(); return buf.Write(p) }))
	defer log.SetOutput(os.Stderr)
	logged := func() string { mu.Lock(); defer mu.Unlock(); return buf.String() }

	release := make(chan struct{})
	j := newJobs(t, fakeStart("FAIL image: boom\n", release, errors.New("exit status 1")), time.Now)
	_, _ = j.Start()
	if got := logged(); strings.Count(got, "box setup started from the page (job 1)") != 1 {
		t.Fatalf("log after Start = %q", got)
	}
	close(release)
	settle(t, j)
	got := logged()
	if strings.Count(got, "\n") != 2 || !strings.Contains(got, "box setup from the page ended (job 1): failed after ") || !strings.Contains(got, "FAIL image: boom") {
		t.Fatalf("log after the end = %q, want a start line and an end line with state, elapsed and error", got)
	}
	j = newJobs(t, fakeStart("", nil, nil), time.Now)
	_, _ = j.Start()
	settle(t, j)
	if got := logged(); !strings.Contains(got, "box setup from the page ended (job 1): done after ") {
		t.Fatalf("log = %q", got)
	}
}

type writerFunc func([]byte) (int, error)

func (f writerFunc) Write(p []byte) (int, error) { return f(p) }

// M1: a setup run from a replaced binary would be another version's. Start refuses
// when the executable is no longer the file serve started from (an mv upgrade makes
// a new inode), starts nothing, and a running job still reads as running.
func TestBoxSetupRefusesAReplacedBinary(t *testing.T) {
	dir := t.TempDir()
	exe := filepath.Join(dir, "culibox")
	if err := os.WriteFile(exe, []byte("v1"), 0o700); err != nil {
		t.Fatal(err)
	}
	same := exeUnchanged(exe)
	if !same() {
		t.Fatal("an untouched binary reads as replaced")
	}
	starts := 0
	j := newJobs(t, func(*os.File) (func() error, error) { starts++; return func() error { return nil }, nil }, time.Now)
	j.exeSame = same
	if _, err := j.Start(); err != nil {
		t.Fatalf("Start with the same binary: %v", err)
	}
	settle(t, j)

	// Replaced by rename: a new file at the path.
	next := filepath.Join(dir, "culibox.new")
	if err := os.WriteFile(next, []byte("v2"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(next, exe); err != nil {
		t.Fatal(err)
	}
	if same() {
		t.Fatal("a binary replaced by rename reads as unchanged")
	}
	if _, err := j.Start(); !errors.Is(err, web.ErrBinaryReplaced) {
		t.Fatalf("Start after replace: %v, want ErrBinaryReplaced", err)
	}
	if starts != 1 {
		t.Fatalf("starts = %d, a refused Start must not launch anything", starts)
	}
	if got, _ := j.Status(); got.ID != 1 || got.State != "done" {
		t.Fatalf("the refusal replaced the last job: %+v", got)
	}

	// Gone from disk: refused too. A missing file is not "same".
	if err := os.Remove(exe); err != nil {
		t.Fatal(err)
	}
	if same() {
		t.Fatal("a missing binary reads as unchanged")
	}
	if _, err := j.Start(); !errors.Is(err, web.ErrBinaryReplaced) {
		t.Fatalf("Start with the file gone: %v", err)
	}
}

func TestBoxSetupHookNeedsTheBoxLayer(t *testing.T) {
	if got := boxSetupHook(nil, "", ""); got != nil {
		t.Fatalf("no layer: got %v, want nil so the route does not exist", got)
	}
	if explicitConfigPath("/x/c.json", false) != "" || explicitConfigPath("/x/c.json", true) != "/x/c.json" {
		t.Fatal("explicitConfigPath")
	}
}

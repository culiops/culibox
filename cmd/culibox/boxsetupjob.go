package main

import (
	"io"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/culiops/culibox/internal/web"
)

// The page's copy of box setup's output: the last boxSetupTailLines lines, each
// at most boxSetupLineRunes runes, with no control character or ANSI escape in
// them. `\r` ends a line, as a progress bar's redraw does.
const (
	boxSetupTailLines = 40
	boxSetupLineRunes = 240
	// boxSetupLineBytes caps what one unfinished line holds in memory; a
	// 240-rune line needs at most 4 bytes a rune, the rest is slack for the
	// multi-byte controls that are dropped afterwards.
	boxSetupLineBytes = 4096

	boxSetupCommand = "culibox box setup"
)

// Escape-sequence states of lineTail.Write.
const (
	tsText     = iota
	tsEsc      // after ESC
	tsEscInter // ESC then intermediate bytes (charset selects: ESC ( B)
	tsCSI      // ESC [ ... until a final byte
	tsStr      // OSC, DCS, SOS, PM, APC string: until BEL or ESC \
	tsStrEsc   // ESC inside such a string
)

// lineTail is an io.Writer that keeps the bounded tail of what it was given. It
// is safe for concurrent use. State carries across Write calls, so an escape or
// a multi-byte rune split between two writes comes out whole.
type lineTail struct {
	mu       sync.Mutex
	state    int
	cur      []byte
	lines    []string
	lastFail string // the last finished line that starts "FAIL ", kept after it leaves lines
}

func newLineTail() *lineTail { return &lineTail{} }

// Write never fails and always consumes all of p.
func (t *lineTail) Write(p []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	for _, b := range p {
		for t.step(b) {
		}
	}
	return len(p), nil
}

// step feeds one byte to the state machine; true = feed the same byte again
// (the sequence it was in ended without it).
func (t *lineTail) step(b byte) bool {
	switch t.state {
	case tsEsc:
		switch {
		case b == '[':
			t.state = tsCSI
		case b == ']' || b == 'P' || b == 'X' || b == '^' || b == '_':
			t.state = tsStr
		case b >= 0x20 && b <= 0x2f:
			t.state = tsEscInter
		case b == 0x1b:
			// ESC ESC: still one sequence start.
		case b >= 0x30 && b <= 0x7e:
			t.state = tsText
		default:
			t.state = tsText
			return true
		}
	case tsEscInter:
		switch {
		case b >= 0x20 && b <= 0x2f:
		case b >= 0x30 && b <= 0x7e:
			t.state = tsText
		default:
			t.state = tsText
			return true
		}
	case tsCSI:
		switch {
		case b >= 0x20 && b <= 0x3f:
		case b >= 0x40 && b <= 0x7e:
			t.state = tsText
		default:
			t.state = tsText
			return true
		}
	case tsStr:
		switch b {
		case 0x07:
			t.state = tsText
		case 0x1b:
			t.state = tsStrEsc
		case '\n', '\r':
			// An unterminated string must not swallow the output after it.
			t.state = tsText
			return true
		}
	case tsStrEsc:
		t.state = tsText
		if b != '\\' {
			return true
		}
	default:
		switch {
		case b == 0x1b:
			t.state = tsEsc
		case b == '\n' || b == '\r':
			t.endLine()
		case b == '\t':
			t.add(' ')
		case b < 0x20 || b == 0x7f:
			// Other C0 controls and DEL are dropped.
		default:
			t.add(b)
		}
	}
	return false
}

func (t *lineTail) add(b byte) {
	if len(t.cur) < boxSetupLineBytes {
		t.cur = append(t.cur, b)
	}
}

// endLine finishes the line in progress; an empty one adds nothing.
func (t *lineTail) endLine() {
	line := cleanLine(string(t.cur))
	t.cur = t.cur[:0]
	if line == "" {
		return
	}
	if strings.HasPrefix(line, "FAIL ") {
		t.lastFail = line
	}
	if len(t.lines) == boxSetupTailLines {
		copy(t.lines, t.lines[1:])
		t.lines = t.lines[:len(t.lines)-1]
	}
	t.lines = append(t.lines, line)
}

// Flush finishes a last line the child never ended.
func (t *lineTail) Flush() {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.state = tsText
	t.endLine()
}

// Lines is the tail so far (never nil).
func (t *lineTail) Lines() []string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return append([]string{}, t.lines...)
}

// LastFail is the last output line that starts "FAIL ", or "".
func (t *lineTail) LastFail() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.lastFail
}

// cleanLine makes s one displayable line: valid UTF-8, no control character
// (the C1 range included), trimmed, at most boxSetupLineRunes runes.
func cleanLine(s string) string {
	s = strings.ToValidUTF8(s, "")
	s = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return -1
		}
		return r
	}, s)
	s = strings.TrimSpace(s)
	if utf8.RuneCountInString(s) > boxSetupLineRunes {
		s = string([]rune(s)[:boxSetupLineRunes])
		s = strings.TrimRightFunc(s, unicode.IsSpace)
	}
	return s
}

// boxSetupJobs runs `culibox box setup` as a child process, one at a time, and
// keeps the last job for the page. It implements web.BoxSetupJobs.
type boxSetupJobs struct {
	start func(w io.Writer) (wait func() error, err error)
	now   func() time.Time

	mu   sync.Mutex
	last int // ID of the newest job
	job  *web.BoxSetupJob
	tail *lineTail
}

// newBoxSetupJobs: start launches the child with w as its stdout and stderr and
// returns how to wait for it; now is the clock.
func newBoxSetupJobs(start func(w io.Writer) (wait func() error, err error), now func() time.Time) *boxSetupJobs {
	return &boxSetupJobs{start: start, now: now}
}

// Start begins a job; web.ErrSetupRunning while one runs. The child is
// launched in the job's own goroutine, which ends when the child exits.
func (j *boxSetupJobs) Start() (web.BoxSetupJob, error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.job != nil && j.job.State == "running" {
		return web.BoxSetupJob{}, web.ErrSetupRunning
	}
	j.last++
	tail := newLineTail()
	j.tail = tail
	j.job = &web.BoxSetupJob{ID: j.last, State: "running", StartedMs: j.now().UnixMilli()}
	go j.run(j.last, tail)
	return j.copyLocked(), nil
}

// run is the job's goroutine: launch, wait, record the end. No timeout and no
// kill: a setup killed half way can leave the macOS VM stopped.
func (j *boxSetupJobs) run(id int, tail *lineTail) {
	wait, err := j.start(tail)
	if err == nil {
		err = wait()
	}
	tail.Flush()
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.job == nil || j.job.ID != id {
		return
	}
	j.job.ElapsedMs = j.now().UnixMilli() - j.job.StartedMs
	if err == nil {
		j.job.State = "done"
		return
	}
	log.Printf("box setup from the page: %v", err)
	j.job.State = "failed"
	j.job.Command = boxSetupCommand
	j.job.Error = tail.LastFail()
	if j.job.Error == "" {
		j.job.Error = "box setup stopped (" + cleanLine(err.Error()) + ")"
	}
}

// Status is the last job, if any.
func (j *boxSetupJobs) Status() (web.BoxSetupJob, bool) {
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.job == nil {
		return web.BoxSetupJob{}, false
	}
	return j.copyLocked(), true
}

// copyLocked is the job with its lines; ElapsedMs comes from the server's clock
// while it runs, so a browser with a skewed clock still shows the right time.
func (j *boxSetupJobs) copyLocked() web.BoxSetupJob {
	c := *j.job
	c.Lines = j.tail.Lines()
	if c.State == "running" {
		c.ElapsedMs = j.now().UnixMilli() - c.StartedMs
	}
	return c
}

// setupCommand is the argv of the child: self, then `box setup`, then `-config
// <path>` only when serve was started with an explicit config. The flag goes
// after the subcommand because parseArgs takes the subcommand from the first
// argument unless that starts with "-". Nothing here comes from a client.
func setupCommand(self, explicit string) []string {
	argv := []string{self, "box", "setup"}
	if explicit != "" {
		argv = append(argv, "-config", explicit)
	}
	return argv
}

// execSetupStart is the real start: the child reads no stdin (/dev/null) and
// writes stdout and stderr to the job's tail. WaitDelay only matters after the
// child has exited (a grandchild holding the pipe must not keep the job
// running); it never kills a running setup.
func execSetupStart(self, explicit string) func(io.Writer) (func() error, error) {
	return func(w io.Writer) (func() error, error) {
		argv := setupCommand(self, explicit)
		cmd := exec.Command(argv[0], argv[1:]...)
		cmd.Stdin = nil
		cmd.Stdout = w
		cmd.Stderr = w
		cmd.WaitDelay = 5 * time.Second
		if err := cmd.Start(); err != nil {
			return nil, err
		}
		return cmd.Wait, nil
	}
}

// boxSetupHook builds web.Server.BoxSetup: nil without a box layer, as
// layerImageFacts is, so a box-less serve has no Set up box. explicitPath is
// serve's explicit -config path ("" when it read the default files); it is made
// absolute here, so the child resolves the same file whatever its directory.
func boxSetupHook(l *boxLayer, explicitPath string) web.BoxSetupJobs {
	if layerImageFacts(l) == nil {
		return nil
	}
	self, err := os.Executable()
	if err != nil {
		log.Printf("box setup from the page is off: cannot find this binary: %v", err)
		return nil
	}
	if explicitPath != "" {
		if explicitPath, err = filepath.Abs(explicitPath); err != nil {
			log.Printf("box setup from the page is off: cannot resolve the config path: %v", err)
			return nil
		}
	}
	return newBoxSetupJobs(execSetupStart(self, explicitPath), time.Now)
}

// explicitConfigPath is the config path the child is told with -config: only
// when serve was started with one.
func explicitConfigPath(path string, explicit bool) string {
	if !explicit {
		return ""
	}
	return path
}

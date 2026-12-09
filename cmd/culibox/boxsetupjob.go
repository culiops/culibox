package main

import (
	"bytes"
	"errors"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/culiops/culibox/internal/web"
)

// The page's copy of box setup's output: read from the tail of the child's log
// file, the last boxSetupTailLines lines, each at most boxSetupLineRunes runes,
// with no control character or ANSI escape in them. `\r` ends a line, as a
// progress bar's redraw does.
const (
	boxSetupTailLines = 40
	boxSetupLineRunes = 240
	// boxSetupLineBytes caps what one unfinished line holds in memory; a
	// 240-rune line needs at most 4 bytes a rune, the rest is slack for the
	// multi-byte controls that are dropped afterwards.
	boxSetupLineBytes = 4096

	boxSetupCommand = "culibox box setup"

	// boxSetupLogName is the child's stdout and stderr, in the data root next to
	// service.log; logTailBytes is how much of its end the page reads.
	boxSetupLogName = "box-setup.log"
	logTailBytes    = 16 << 10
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
	lastKey  string // the last finished line that starts "FAIL " or "refusing: ", kept after it leaves lines
	lastLine string // the last finished line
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
		case b == 0x9b && t.csiByte():
			t.state = tsCSI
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

// csiByte decides what a 0x9b byte is: a lone one is the 8-bit CSI (as ESC [),
// and so is the UTF-8 form of U+009B (C2 9B), whose C2 is taken back; but a 0x9b
// that continues a rune in progress (the ě in C4 9B) is part of that letter.
func (t *lineTail) csiByte() bool {
	n := len(t.cur)
	for back := 1; back <= 3 && back <= n; back++ {
		c := t.cur[n-back]
		if c&0xc0 == 0x80 {
			continue // a continuation byte: keep looking for its lead
		}
		need := 0
		switch {
		case c >= 0xf0 && c <= 0xf4:
			need = 4
		case c >= 0xe0:
			need = 3
		case c >= 0xc2 && c < 0xe0:
			need = 2
		}
		if need > back { // 0x9b is a continuation of the rune this lead opened
			if c == 0xc2 && back == 1 {
				t.cur = t.cur[:n-1] // C2 9B is U+009B itself
				return true
			}
			return false
		}
		return true
	}
	return true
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
	if strings.HasPrefix(line, "FAIL ") || strings.HasPrefix(line, "refusing: ") {
		t.lastKey = line
	}
	t.lastLine = line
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

// Reason is why a failed setup stopped, in the child's words: the last line
// that starts "FAIL " or "refusing: ", else the last line, else "".
func (t *lineTail) Reason() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.lastKey != "" {
		return t.lastKey
	}
	return t.lastLine
}

// dropForce removes every sentence that names -force: the page never points at a
// flag that ends running sessions. The log file keeps the CLI's exact words.
func dropForce(s string) string {
	if !strings.Contains(s, "-force") {
		return s
	}
	var keep []string
	for s != "" {
		sent := s
		if i := strings.Index(s, ". "); i >= 0 {
			sent, s = s[:i+1], strings.TrimLeft(s[i+2:], " ")
		} else {
			s = ""
		}
		if !strings.Contains(sent, "-force") {
			keep = append(keep, sent)
		}
	}
	return strings.Join(keep, " ")
}

// cleanLine makes s one displayable line: valid UTF-8, no control character
// (the C1 range included), no sentence that names -force, trimmed, at most
// boxSetupLineRunes runes.
func cleanLine(s string) string {
	s = strings.ToValidUTF8(s, "")
	s = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return -1
		}
		return r
	}, s)
	s = strings.TrimSpace(dropForce(strings.TrimSpace(s)))
	if utf8.RuneCountInString(s) > boxSetupLineRunes {
		s = string([]rune(s)[:boxSetupLineRunes])
		s = strings.TrimRightFunc(s, unicode.IsSpace)
	}
	return s
}

// readLogTail is the lineTail of the last logTailBytes bytes of the file at path.
// When the read starts inside the file, the partial first line is skipped. A file
// that is missing or unreadable gives an empty tail.
func readLogTail(path string) *lineTail {
	t := newLineTail()
	// Like the writer: no symlink, no blocking on a FIFO, nothing but a regular file.
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return t
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil || !fi.Mode().IsRegular() {
		return t
	}
	off := int64(0)
	if fi.Size() > logTailBytes {
		off = fi.Size() - logTailBytes
	}
	buf := make([]byte, fi.Size()-off)
	n, _ := f.ReadAt(buf, off)
	buf = buf[:n]
	if off > 0 {
		if i := bytes.IndexAny(buf, "\r\n"); i >= 0 {
			buf = buf[i+1:]
		}
	}
	_, _ = t.Write(buf)
	return t
}

// boxSetupJobs runs `culibox box setup` as a child process, one at a time, and
// keeps the last job for the page. It implements web.BoxSetupJobs. The child
// writes to the file at logPath, not to a pipe: stopping serve cannot break a
// pipe under it, and a running job's lines are read from the file's tail.
type boxSetupJobs struct {
	start   func(out *os.File) (wait func() error, err error)
	logPath string
	now     func() time.Time
	exeSame func() bool // nil: never refuses; false = the binary was replaced on disk

	mu    sync.Mutex
	last  int // ID of the newest job
	job   *web.BoxSetupJob
	final []string // the lines of a job that has ended
}

// newBoxSetupJobs: start launches the child with out as its stdout and stderr and
// returns how to wait for it; logPath is the file out is made from; now is the clock.
func newBoxSetupJobs(start func(out *os.File) (wait func() error, err error), logPath string, now func() time.Time) *boxSetupJobs {
	return &boxSetupJobs{start: start, logPath: logPath, now: now}
}

// exeUnchanged remembers the file at path now and returns a check that it is
// still that very file (an mv-over upgrade makes a new inode; serve holds the old
// one open, so the old identity cannot be reused). A missing file is not the same.
func exeUnchanged(path string) func() bool {
	before, err := os.Stat(path)
	return func() bool {
		if err != nil {
			return false
		}
		now, err := os.Stat(path)
		return err == nil && os.SameFile(before, now)
	}
}

// errLogNotRegular: something other than a regular file is at the log path.
var errLogNotRegular = errors.New("not a regular file")

// openSetupLog creates or truncates the log, 0600, as privateLog opens service.log:
// never through a symlink (O_NOFOLLOW), and only a regular file. O_NONBLOCK makes a
// FIFO there fail with ENXIO instead of blocking Start, which holds the job lock; it
// does nothing to a regular file, which is all the child gets.
func openSetupLog(path string) (*os.File, error) { return openPrivateLog(path, os.O_TRUNC) }

// openSetupLogAppend is openSetupLog that keeps what the file holds and appends.
func openSetupLogAppend(path string) (*os.File, error) { return openPrivateLog(path, os.O_APPEND) }

func openPrivateLog(path string, mode int) (*os.File, error) {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|mode|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0o600)
	if err != nil {
		if errors.Is(err, syscall.ELOOP) || errors.Is(err, syscall.ENXIO) { // a symlink; a FIFO nobody reads
			return nil, errLogNotRegular
		}
		return nil, err
	}
	fi, err := f.Stat()
	if err == nil && !fi.Mode().IsRegular() {
		err = errLogNotRegular
	}
	if err == nil {
		err = f.Chmod(0o600) // an older, wider file
	}
	if err != nil {
		f.Close()
		return nil, err
	}
	return f, nil
}

// Start begins a job; web.ErrSetupRunning while one runs, web.ErrBinaryReplaced
// (nothing started) when the executable changed on disk. It creates the log file
// (0600, truncated); the child is launched in the job's own goroutine, which ends
// when the child exits. A log file that cannot be made fails the job at once.
func (j *boxSetupJobs) Start() (web.BoxSetupJob, error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.job != nil && j.job.State == "running" {
		return web.BoxSetupJob{}, web.ErrSetupRunning
	}
	if j.exeSame != nil && !j.exeSame() {
		return web.BoxSetupJob{}, web.ErrBinaryReplaced
	}
	j.last++
	id := j.last
	j.final = nil
	f, err := openSetupLog(j.logPath)
	if err != nil {
		reason := cleanLine(err.Error())
		if errors.Is(err, errLogNotRegular) {
			reason = boxSetupLogName + " is not a regular file; remove it and try again"
		} else {
			var pe *os.PathError
			if errors.As(err, &pe) {
				reason = "cannot write " + boxSetupLogName + ": " + cleanLine(pe.Err.Error())
			}
		}
		log.Printf("box setup from the page (job %d) could not start: %s: %v", id, j.logPath, err)
		j.job = &web.BoxSetupJob{ID: id, State: "failed", StartedMs: j.now().UnixMilli(), Command: boxSetupCommand,
			Error: "box setup stopped (" + reason + ")"}
		return j.copyLocked(), nil
	}
	log.Printf("box setup started from the page (job %d)", id)
	j.job = &web.BoxSetupJob{ID: id, State: "running", StartedMs: j.now().UnixMilli()}
	go j.run(id, f)
	return j.copyLocked(), nil
}

// run is the job's goroutine: launch, close serve's copy of the log descriptor
// (the child has its own), wait, record the end. No timeout and no kill: a setup
// killed half way can leave the macOS VM stopped.
func (j *boxSetupJobs) run(id int, f *os.File) {
	wait, err := j.start(f)
	f.Close()
	if err == nil {
		err = wait()
	}
	tail := readLogTail(j.logPath)
	tail.Flush()
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.job == nil || j.job.ID != id {
		return
	}
	elapsed := j.now().UnixMilli() - j.job.StartedMs
	j.job.ElapsedMs = elapsed
	j.final = tail.Lines()
	if err == nil {
		log.Printf("box setup from the page ended (job %d): done after %s", id, (time.Duration(elapsed) * time.Millisecond).Round(time.Second))
		j.job.State = "done"
		return
	}
	msg := tail.Reason()
	if msg == "" {
		msg = "box setup stopped (" + cleanLine(err.Error()) + ")"
	}
	log.Printf("box setup from the page ended (job %d): failed after %s (%v): %s", id, (time.Duration(elapsed) * time.Millisecond).Round(time.Second), err, msg)
	j.job.State = "failed"
	j.job.Command = boxSetupCommand
	j.job.Error = msg
}

// Status is the last job, if any.
func (j *boxSetupJobs) Status() (web.BoxSetupJob, bool) {
	j.mu.Lock()
	if j.job == nil {
		j.mu.Unlock()
		return web.BoxSetupJob{}, false
	}
	c := j.copyLocked()
	running := c.State == "running"
	j.mu.Unlock()
	if running {
		c.Lines = readLogTail(j.logPath).Lines() // outside the lock: a file read
	}
	return c, true
}

// copyLocked is the job with its lines (an ended job's; a running job's come from
// the file, see Status); ElapsedMs comes from the server's clock while it runs, so
// a browser with a skewed clock still shows the right time.
func (j *boxSetupJobs) copyLocked() web.BoxSetupJob {
	c := *j.job
	c.Lines = append([]string{}, j.final...)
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

// execSetupCmd is the child: it reads no stdin (/dev/null) and writes stdout and
// stderr to out, the log file itself (not a pipe, and the same descriptor for
// both, so what docker prints is in the file too). It has its own process group,
// so a Ctrl-C or a group signal aimed at serve does not reach it, and no pipe
// whose reader dies with serve: stopping serve never kills a running setup. No
// timeout, no kill from here.
func execSetupCmd(self, explicit string, out *os.File) *exec.Cmd {
	argv := setupCommand(self, explicit)
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Stdin = nil
	cmd.Stdout = out
	cmd.Stderr = out
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	return cmd
}

// execSetupStart is the real start.
func execSetupStart(self, explicit string) func(*os.File) (func() error, error) {
	return func(out *os.File) (func() error, error) {
		cmd := execSetupCmd(self, explicit, out)
		if err := cmd.Start(); err != nil {
			return nil, err
		}
		return cmd.Wait, nil
	}
}

// boxSetupHook builds web.Server.BoxSetup: nil without a box layer, as
// layerImageFacts is, so a box-less serve has no Set up box. dataDir holds the
// child's log (box-setup.log, next to service.log). explicitPath is serve's
// explicit -config path ("" when it read the default files); it is made absolute
// here, so the child resolves the same file whatever its directory.
func boxSetupHook(l *boxLayer, dataDir, explicitPath string) web.BoxSetupJobs {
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
	j := newBoxSetupJobs(execSetupStart(self, explicitPath), filepath.Join(dataDir, boxSetupLogName), time.Now)
	j.exeSame = exeUnchanged(self) // the file this serve runs from, as of now
	return j
}

// explicitConfigPath is the config path the child is told with -config: only
// when serve was started with one.
func explicitConfigPath(path string, explicit bool) string {
	if !explicit {
		return ""
	}
	return path
}

package toolstore

import (
	"fmt"
	"strings"
	"sync"
	"unicode"
	"unicode/utf8"
)

const (
	// logMarkBytes is room for the line that stands for what was left out.
	logMarkBytes = 64
	// containerMark starts every line the container wrote. What it says comes from
	// a hostile archive, and without the mark it could read as CuliBox's own word.
	containerMark = "| "
)

// jobLog is the log of one job: its own lines and the container's stderr. It
// keeps the first and the last part of at most max bytes together. A container
// can print names out of a hostile archive, so everything that could steer a
// terminal, break a line or hide text is written as an escape. Writes never
// block and never fail. Safe for concurrent use.
type jobLog struct {
	max int

	mu         sync.Mutex
	head, tail []byte
	cut        int64  // bytes left out between the two
	rest       []byte // the start of a character whose end has not come yet
	open       bool   // the last line has no end yet
}

// containerLog is the end of a jobLog that the container's stderr goes to.
type containerLog struct{ l *jobLog }

// Write runs in a goroutine of os/exec, where nobody else could catch a panic.
func (w containerLog) Write(p []byte) (int, error) {
	err := guarded("the log of a container", func() error { w.l.container(p); return nil })
	return len(p), err
}

func (l *jobLog) container(p []byte) {
	l.mu.Lock()
	defer l.mu.Unlock()
	b := append(l.rest, p...)
	l.rest = nil
	for len(b) > 0 && utf8.FullRune(b) {
		r, n := utf8.DecodeRune(b)
		l.putMarked(escapeLogRune(r, b[:n]))
		b = b[n:]
	}
	l.rest = append([]byte(nil), b...)
}

// line adds one line of CuliBox's own.
func (l *jobLog) line(s string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, b := range l.rest {
		l.putMarked(fmt.Sprintf(`\x%02x`, b))
	}
	l.rest = nil
	if l.open {
		l.put("\n")
	}
	b := []byte(strings.ReplaceAll(s, "\n", "; "))
	for len(b) > 0 {
		r, n := utf8.DecodeRune(b)
		l.put(escapeLogRune(r, b[:n]))
		b = b[n:]
	}
	l.put("\n")
}

// putMarked is put for the container's text. Callers hold mu.
func (l *jobLog) putMarked(s string) {
	if !l.open {
		l.put(containerMark)
	}
	l.put(s)
}

// put adds one escaped character. Callers hold mu.
func (l *jobLog) put(s string) {
	l.open = s != "\n"
	if len(l.tail) == 0 && l.cut == 0 && len(l.head)+len(s) <= l.max/2 {
		l.head = append(l.head, s...)
		return
	}
	l.tail = append(l.tail, s...)
	// Cut at twice the size, so not every character moves all the others.
	if keep := l.tailMax(); len(l.tail) > 2*keep {
		l.cut += int64(len(l.tail) - keep)
		l.tail = append(l.tail[:0], l.tail[len(l.tail)-keep:]...)
	}
}

func (l *jobLog) tailMax() int { return l.max - l.max/2 - logMarkBytes }

// text is the log as it is now, at most max bytes.
func (l *jobLog) text() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	tail, cut := l.tail, l.cut
	if over := len(tail) - l.tailMax(); over > 0 {
		cut += int64(over)
		tail = tail[over:]
	}
	if cut == 0 {
		return string(l.head) + string(tail)
	}
	// The cut fell anywhere: go on at the next line, or at least at a character.
	skip, mark := strings.IndexByte(string(tail), '\n')+1, ""
	if skip == 0 {
		mark = containerMark // only the container writes a line this long
	}
	for skip < len(tail) && !utf8.RuneStart(tail[skip]) {
		skip++
	}
	return fmt.Sprintf("%s\n[%d bytes left out]\n%s%s", strings.TrimSuffix(string(l.head), "\n"), cut+int64(skip), mark, tail[skip:])
}

// last is the last n lines.
func (l *jobLog) last(n int) []string {
	text := strings.TrimSuffix(l.text(), "\n")
	if text == "" {
		return nil
	}
	lines := strings.Split(text, "\n")
	return lines[max(0, len(lines)-n):]
}

// escapeLogRune is r, or its escape when it is not plain text; raw is its bytes.
func escapeLogRune(r rune, raw []byte) string {
	switch {
	case r == '\n':
		return "\n"
	case r == utf8.RuneError && len(raw) == 1:
		return fmt.Sprintf(`\x%02x`, raw[0])
	case r == '\r':
		return `\r`
	case r < utf8.RuneSelf && unicode.IsControl(r):
		return fmt.Sprintf(`\x%02x`, r)
	case unicode.IsControl(r), unicode.In(r, unicode.Cf, unicode.Zl, unicode.Zp):
		if r > 0xffff {
			return fmt.Sprintf(`\U%08x`, r)
		}
		return fmt.Sprintf(`\u%04x`, r)
	}
	return string(raw)
}

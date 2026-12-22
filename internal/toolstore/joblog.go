package toolstore

import (
	"fmt"
	"strings"
	"sync"
	"unicode"
	"unicode/utf8"
)

// logMarkBytes is room for the line that stands for what was left out.
const logMarkBytes = 64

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

func (l *jobLog) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	b := append(l.rest, p...)
	for len(b) > 0 && utf8.FullRune(b) {
		r, n := utf8.DecodeRune(b)
		l.put(escapeLogRune(r, b[:n]))
		b = b[n:]
	}
	l.rest = append([]byte(nil), b...)
	return len(p), nil
}

// line adds one line of CuliBox's own.
func (l *jobLog) line(s string) {
	l.mu.Lock()
	for _, b := range l.rest {
		l.put(fmt.Sprintf(`\x%02x`, b))
	}
	l.rest = nil
	if l.open {
		l.put("\n")
	}
	l.mu.Unlock()
	l.Write([]byte(strings.ReplaceAll(s, "\n", "; ") + "\n"))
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
	skip := strings.IndexByte(string(tail), '\n') + 1
	for skip < len(tail) && !utf8.RuneStart(tail[skip]) {
		skip++
	}
	return fmt.Sprintf("%s\n[%d bytes left out]\n%s", l.head, cut+int64(skip), tail[skip:])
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

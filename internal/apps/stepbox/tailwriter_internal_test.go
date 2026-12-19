package stepbox

import (
	"bytes"
	"strings"
	"testing"
)

// tailWriter keeps the last max bytes, whatever the write sizes, and says
// whether it dropped any. The cause of an exit is at the end of stderr.
func TestTailWriterKeepsTheLastBytes(t *testing.T) {
	cases := []struct {
		name   string
		max    int
		writes []string
		want   string
		cut    bool
	}{
		{"under the cap", 10, []string{"abc", "def"}, "abcdef", false},
		{"exactly the cap", 6, []string{"abc", "def"}, "abcdef", false},
		{"over the cap by pieces", 4, []string{"ab", "cd", "ef"}, "cdef", true},
		{"one write over the cap", 4, []string{"abcdefgh"}, "efgh", true},
		{"a big write after a small one", 4, []string{"zz", "abcdefgh"}, "efgh", true},
		{"a small write after a full window", 4, []string{"abcd", "e"}, "bcde", true},
		{"a window-sized write after a small one drops it", 4, []string{"ab", "cdef"}, "cdef", true},
		{"a window-sized write into an empty writer drops nothing", 4, []string{"cdef"}, "cdef", false},
		{"nothing written", 4, nil, "", false},
		{"empty writes", 4, []string{"", ""}, "", false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			w := &tailWriter{max: c.max}
			for _, s := range c.writes {
				if n, err := w.Write([]byte(s)); n != len(s) || err != nil {
					t.Fatalf("Write(%q) = %d, %v", s, n, err)
				}
			}
			if string(w.tail()) != c.want || w.wasCut() != c.cut {
				t.Fatalf("kept %q cut %v, want %q cut %v", w.tail(), w.wasCut(), c.want, c.cut)
			}
		})
	}
}

// The writer never holds more than max bytes, however much is written, and
// the kept bytes never alias a caller's buffer.
func TestTailWriterBoundedAndOwnsItsBytes(t *testing.T) {
	w := &tailWriter{max: 16}
	buf := bytes.Repeat([]byte("x"), 100)
	for range 1000 {
		w.Write(buf)
		if len(w.buf) > 2*16 || len(w.tail()) > 16 {
			t.Fatalf("holds %d bytes, tail %d", len(w.buf), len(w.tail()))
		}
	}
	p := []byte("abcdefghijklmnopqrstuvwxyz")
	w = &tailWriter{max: 8}
	w.Write(p)
	copy(p, strings.Repeat("!", len(p)))
	if string(w.tail()) != "stuvwxyz" {
		t.Fatalf("kept %q after the caller reused its buffer", w.tail())
	}
}

// Once the window is full a small write does not shift it: the buffer may grow
// to twice the window and is shifted once, so a step that writes one byte at a
// time costs O(1) a byte, not a copy of the window. The tail and the cut flag
// stay right all the way.
func TestTailWriterShiftsOncePerWindow(t *testing.T) {
	const max = 64
	w := &tailWriter{max: max}
	var all []byte
	shifts := 0
	for i := 0; i < 10*max; i++ {
		before := len(w.buf)
		b := byte('a' + i%26)
		w.Write([]byte{b})
		all = append(all, b)
		if len(w.buf) < before+1 {
			shifts++
		}
		want := all[max*0:]
		if len(want) > max {
			want = want[len(want)-max:]
		}
		if string(w.tail()) != string(want) {
			t.Fatalf("write %d: tail %q, want %q", i, w.tail(), want)
		}
		if w.wasCut() != (len(all) > max) {
			t.Fatalf("write %d: cut %v with %d bytes written", i, w.wasCut(), len(all))
		}
		if len(w.buf) > 2*max {
			t.Fatalf("write %d: holds %d bytes", i, len(w.buf))
		}
	}
	// 640 bytes at 1 byte a time: a shift when the buffer passes 2*max, so about
	// one per max bytes, not one per byte.
	if shifts > 10 {
		t.Fatalf("%d shifts for %d bytes of 1-byte writes", shifts, 10*max)
	}
}

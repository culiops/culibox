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
			if string(w.b) != c.want || w.cut != c.cut {
				t.Fatalf("kept %q cut %v, want %q cut %v", w.b, w.cut, c.want, c.cut)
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
		if len(w.b) > 16 {
			t.Fatalf("holds %d bytes", len(w.b))
		}
	}
	p := []byte("abcdefghijklmnopqrstuvwxyz")
	w = &tailWriter{max: 8}
	w.Write(p)
	copy(p, strings.Repeat("!", len(p)))
	if string(w.b) != "stuvwxyz" {
		t.Fatalf("kept %q after the caller reused its buffer", w.b)
	}
}

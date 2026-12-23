package session

import (
	"bytes"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestLostModesFollowWhatLeaves(t *testing.T) {
	const on, off, alt, normal = "\x1b[?2004h", "\x1b[?2004l", "\x1b[?1049h", "\x1b[?1049l"
	for _, c := range []struct{ name, out, want string }{
		{"text", "hello [?2004h", ""},
		{"on", "a" + on + "b", on},
		{"off", on + "ls\r\n" + off, on + off},
		{"on again", on + off + on, on},
		{"only off", off + normal, ""},
		{"among others", "\x1b[?1049;2004;25h", alt + on},
		{"others turned off", on + "\x1b[?1000;25l", on},
		{"another number", "\x1b[?12004h\x1b[?20040h\x1b[?200;4h\x1b[?10490h", ""},
		{"not a private mode", "\x1b[2004h", ""},
		{"the question whether it is on", "\x1b[?2004$p", ""},
		{"saved, restored", "\x1b[?2004s\x1b[?2004r", ""},
		{"a full reset", on + alt + "\x1bc", on + off},
		{"a soft reset leaves the screen", on + alt + "\x1b[!p", alt + on + off},
		{"not a reset", on + "\x1b[c\x1b(c\x1b[0c\x1b[!q", on},
		{"broken off by another sequence", "\x1b[?20\x1b[?2004h", on},
		{"cancelled", "\x1b[?2004\x18h", ""},
		{"two escapes", "\x1b" + on, on},
		{"right after a title", "\x1b]0;x\x1b\\" + on, on},
		{"a number without end", "\x1b[?" + strings.Repeat("9", 100) + "2004h" + on, on},
		{"the alternate screen, and back", alt + "x" + normal, ""},
		{"its older numbers", "\x1b[?47h", alt},
		{"its older numbers, off", alt + "\x1b[?1047l", ""},
		{"vim in a shell", on + off + alt + on, alt + on},
		// The rest of the sequence is still in the ring.
		{"cut after the escape", on + "\x1b", on + "\x1b"},
		{"cut in a number", alt + "\x1b[?20", alt + "\x1b[?20"},
		{"cut after a parameter", "\x1b[?1049;2004", "\x1b[?1049;2004"},
	} {
		t.Run(c.name, func(t *testing.T) {
			var whole, bytewise lostModes
			whole.feed([]byte(c.out))
			for i := range len(c.out) {
				bytewise.feed([]byte(c.out[i : i+1]))
			}
			for how, m := range map[string]*lostModes{"at once": &whole, "byte by byte": &bytewise} {
				if got := string(m.prelude()); got != c.want {
					t.Errorf("%s: %q, want %q", how, got, c.want)
				}
			}
		})
	}
}

// ringSession is a session with no process: its output is what the test appends.
func ringSession(capacity int, output ...string) *Session {
	s := &Session{ID: "s1", rb: newRing(capacity)}
	s.cond = sync.NewCond(&s.mu)
	for _, o := range output {
		s.rb.append([]byte(o))
	}
	return s
}

// The page's terminal starts with both modes off, and a program says them once, at
// its start: Claude repeats neither when it repaints (measured, 2.1.357). When the
// ring no longer holds them, the replay starts with them. The screen matters as much
// as the paste mode: vim in a shell turns both on, and a page told only of the
// second would take it for a shell at its prompt and type a saved command into it.
func TestReplayStartsWithTheModesTheRingLost(t *testing.T) {
	const on, off, alt = "\x1b[?2004h", "\x1b[?2004l", "\x1b[?1049h"
	filler := strings.Repeat("x", 64)
	for _, c := range []struct {
		name   string
		output []string
		want   string // the first frame: what comes before the ring's bytes, and those
	}{
		{"on, scrolled out", []string{on, filler}, on + filler},
		{"cut in two by the ring's start", []string{on + filler[:60]}, on + filler[:60]},
		{"off again, scrolled out", []string{on, off, filler}, on + off + filler},
		{"on lost, off held", []string{on, filler[:56], off}, on + filler[:56] + off},
		{"never on", []string{"$ ", filler}, filler},
		{"still in the ring", []string{on, "$ "}, on + "$ "},
		{"vim in a shell", []string{on, off, alt + on, filler}, alt + on + filler},
		// What was printed before it belongs to the normal screen.
		{"a program that took the screen after the ring's start", []string{filler, "$ vim\r\n", alt}, filler[:64-7-8] + "$ vim\r\n" + alt},
	} {
		t.Run(c.name, func(t *testing.T) {
			s := ringSession(64, c.output...)
			s.rb.markSeen(s.rb.end())
			out, cancel, _ := s.Subscribe()
			defer cancel()
			if got := string(nextFrame(t, out, 2*time.Second)); got != c.want {
				t.Fatalf("first frame %q, want %q", got, c.want)
			}
			if got := nextFrame(t, out, 2*time.Second); len(got) != 0 {
				t.Fatalf("second frame %q, want it empty", got)
			}
		})
	}
	t.Run("nobody watched: the first frame carries them alone", func(t *testing.T) {
		s := ringSession(64, on, filler)
		out, cancel, _ := s.Subscribe()
		defer cancel()
		if first, second := nextFrame(t, out, 2*time.Second), nextFrame(t, out, 2*time.Second); string(first) != on || string(second) != filler {
			t.Fatalf("frames %q, %q", first, second)
		}
	})
}

// A viewer that fell behind gets a full reset and the ring: the reset turns the modes off.
func TestResyncTellsTheLostModes(t *testing.T) {
	s := ringSession(64, "\x1b[?2004h")
	sub := &subscription{out: make(chan []byte), stop: make(chan struct{})} // takes nothing ahead of its reader
	s.sub = sub
	go s.deliver(sub, 0)
	defer close(sub.stop)
	nextFrame(t, sub.out, 2*time.Second)
	// deliver now waits for the second frame to be taken: the ring moves past it.
	s.mu.Lock()
	s.rb.append(bytes.Repeat([]byte("x"), 100))
	s.mu.Unlock()
	nextFrame(t, sub.out, 2*time.Second)
	if got, want := string(nextFrame(t, sub.out, 2*time.Second)), "\x1bc\x1b[?2004h"+strings.Repeat("x", 64); got != want {
		t.Fatalf("resync %q, want %q", got, want)
	}
}

// All output passes it once the ring is full. Compare with the copy the ring makes of the same chunk.
func BenchmarkLostModes(b *testing.B) {
	for name, line := range map[string]string{"text": "a line of plain output from a build\r\n", "tui": "\x1b[12;40H\x1b[38;5;244m│\x1b[39m word \x1b[1mbold\x1b[22m"} {
		chunk := []byte(strings.Repeat(line, 4096/len(line)))
		b.Run(name, func(b *testing.B) {
			var m lostModes
			b.SetBytes(int64(len(chunk)))
			b.ReportAllocs()
			for b.Loop() {
				m.feed(chunk)
			}
		})
		b.Run(name+"/ring", func(b *testing.B) {
			r := newRing(128 << 10)
			r.append(make([]byte, 128<<10))
			b.SetBytes(int64(len(chunk)))
			for b.Loop() {
				r.append(chunk)
			}
		})
	}
}

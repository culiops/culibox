package session

import "bytes"

// attachPreamble is the alternate-screen switch an abduco client writes as the very
// first bytes of an attach stream. It is abduco's, not the agent's: it leaves
// every session in xterm.js's alternate buffer, which has no scrollback — and a
// buffer with no scrollback makes xterm translate the mouse wheel into cursor
// keys, typing `^[[B` into whatever is reading (a terraform prompt, say).
const attachPreamble = "\x1b[?1049h"

// attachHome is what abduco writes right after attachPreamble: the cursor goes to
// the top left. Nothing is there yet for a session's first client. For a later one
// (#484) the page still shows the screen, and the program would draw its next line
// over the top of it.
const attachHome = "\x1b[H"

// preambleTrimmer removes one attachPreamble from the start of a stream and
// then gets out of the way. Anchoring at offset 0 is what keeps an inner
// program's own alternate-screen switch (vim, less) working: that one arrives
// later in the stream, by which point the trimmer is done.
//
// The zero value is ready to use. Only the pump goroutine touches it.
type preambleTrimmer struct {
	// home takes attachHome too: set for a client that joins a drawn screen.
	home bool
	done bool
	held []byte
}

// filter maps one PTY read to the bytes that should be appended to the ring. It
// returns no bytes while the stream so far is still a proper prefix of the
// preamble — a read can split those 8 bytes anywhere, so the decision has to
// wait for enough of them.
func (t *preambleTrimmer) filter(p []byte) []byte {
	if t.done {
		return p
	}
	t.held = append(t.held, p...)
	want := attachPreamble
	if t.home {
		want += attachHome
	}
	if len(t.held) < len(want) && bytes.HasPrefix([]byte(want), t.held) {
		return nil
	}
	out := t.take()
	rest, ok := bytes.CutPrefix(out, []byte(attachPreamble))
	if !ok {
		return out // diverged: this stream has no preamble
	}
	if t.home {
		rest = bytes.TrimPrefix(rest, []byte(attachHome))
	}
	return rest
}

// flush returns the bytes still held when the stream ends, so a session that
// dies mid-preamble loses nothing.
func (t *preambleTrimmer) flush() []byte {
	if t.done {
		return nil
	}
	return t.take()
}

// take marks the trimmer finished and hands over whatever it was holding.
func (t *preambleTrimmer) take() []byte {
	t.done = true
	out := t.held
	t.held = nil
	return out
}

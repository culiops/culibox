package session

import (
	"bytes"
	"maps"
)

// lostModes follows the bytes that leave the ring, for the modes a terminal that is
// given the rest has to be told first: bracketed paste (DEC private mode 2004) and
// the alternate screen (1049, 1047, 47). A program says them once, when it starts;
// Claude Code repeats neither when it repaints (measured with 2.1.357), though it
// does its mouse modes. Without them a reloaded page takes a program for one that
// accepts no paste, and vim in a shell for the shell at its prompt.
//
// It knows as much of the escape sequences as xterm.js acts on for these modes, and
// one can be cut anywhere. The zero value is ready.
type lostModes struct {
	paste, pasteSeen bool // on; was ever on
	alt              bool

	at               lostAt
	num              int  // the parameter being read
	hasPaste, hasAlt bool // what the parameters before it name

	seq [64]byte // the sequence so far
	n   int
}

type lostAt uint8

const (
	atText    lostAt = iota
	atEsc            // ESC
	atCSI            // ESC [
	atPrivate        // ESC [ ? and its parameters
	atSoft           // ESC [ !
)

func (m *lostModes) feed(p []byte) {
	for i := 0; i < len(p); i++ {
		if m.at == atText {
			n := bytes.IndexByte(p[i:], 0x1b)
			if n < 0 {
				return
			}
			i += n
		}
		m.step(p[i])
	}
}

func (m *lostModes) step(c byte) {
	at := m.at
	m.at = atText
	if c == 0x1b { // starts a sequence, also in the middle of another
		m.at, m.n = atEsc, 0
	} else if m.n == len(m.seq) { // longer than any real one
		return
	}
	m.seq[m.n] = c
	m.n++
	if c == 0x1b {
		return
	}
	switch at {
	case atEsc:
		switch c {
		case '[':
			m.at = atCSI
		case 'c': // full reset
			m.paste, m.alt = false, false
		}
	case atCSI:
		switch c {
		case '?':
			m.at, m.num, m.hasPaste, m.hasAlt = atPrivate, 0, false, false
		case '!':
			m.at = atSoft
		}
	case atSoft:
		if c == 'p' { // soft reset: the screen stays
			m.paste = false
		}
	case atPrivate:
		switch {
		case c >= '0' && c <= '9':
			m.at, m.num = atPrivate, min(m.num*10+int(c-'0'), 1<<20)
		case c == ';':
			m.param()
			m.at, m.num = atPrivate, 0
		case c == 'h' || c == 'l':
			m.param()
			if m.hasPaste {
				m.paste = c == 'h'
				m.pasteSeen = m.pasteSeen || m.paste
			}
			if m.hasAlt {
				m.alt = c == 'h'
			}
		}
	}
}

func (m *lostModes) param() {
	switch m.num {
	case 2004:
		m.hasPaste = true
	case 47, 1047, 1049:
		m.hasAlt = true
	}
}

// prelude brings a new terminal to where the ring starts, as far as these modes go,
// with the start of a sequence whose rest the ring holds. A paste mode that was on
// and is off is said as both: the page tells a program that has it off for now from
// one that never had it. Never nil, as a frame is.
func (m *lostModes) prelude() []byte {
	out := []byte{}
	if m.alt {
		out = append(out, "\x1b[?1049h"...)
	}
	if m.pasteSeen {
		out = append(out, "\x1b[?2004h"...)
		if !m.paste {
			out = append(out, "\x1b[?2004l"...)
		}
	}
	if m.at != atText {
		out = append(out, m.seq[:m.n]...)
	}
	return out
}

// termModes is what lostModes knows once a stream was read, as a session's record
// keeps it: CuliBox has no output from before its own restart, and a program that
// says its modes once does not say them again.
//
// A program that ends while CuliBox is down leaves them wrong. A shell sets the paste
// mode again at its next prompt, but not the screen: until the next full-screen
// program ends there, the page takes it for one and types no saved command into it.
// Without the screen it would take vim for the shell and type into that.
type termModes struct {
	Paste     bool `json:"paste,omitempty"`
	PasteSeen bool `json:"paste_seen,omitempty"`
	Alt       bool `json:"alt,omitempty"`
}

// modes are the terminal's modes after all output so far.
func (r *ring) modes() termModes {
	m := r.lost
	m.feed(r.buf)
	return termModes{Paste: m.paste, PasteSeen: m.pasteSeen, Alt: m.alt}
}

// startsWith makes was the modes at the ring's start. nil, or a ring that let output
// go already, changes nothing: what the program said since counts.
func (r *ring) startsWith(was *termModes) {
	if was == nil || r.start > 0 {
		return
	}
	r.lost.paste, r.lost.pasteSeen, r.lost.alt = was.Paste, was.PasteSeen, was.Alt
}

// recordTermModes keeps every live session's terminal modes in its record. It is
// called at every tick of PollConversations and at the end of the server, so only a
// server that dies can leave a record a few seconds old.
func (m *Manager) recordTermModes() {
	m.modesMu.Lock() // a tick must not write what it read over what the end of the server wrote
	defer m.modesMu.Unlock()
	m.mu.Lock()
	sc := m.sidecar
	sessions := make(map[string]*Session, len(m.sessions))
	maps.Copy(sessions, m.sessions)
	m.mu.Unlock()
	if sc == nil {
		return
	}
	now := make(map[string]termModes, len(sessions))
	for id, s := range sessions {
		s.mu.Lock()
		if !s.exited {
			now[id] = s.rb.modes()
		}
		s.mu.Unlock()
	}
	sc.setTermModes(now)
}

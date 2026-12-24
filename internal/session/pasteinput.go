package session

import (
	"bytes"
	"time"
)

var pasteStart, pasteEnd = []byte("\x1b[200~"), []byte("\x1b[201~")

// pasteGap is the longest pause between two writes of one paste. The page sends
// the pieces of a long one (INPUT_CHUNK_BYTES) without waiting, so only a slow
// connection puts time between them.
const pasteGap = 5 * time.Second

// pasteInput follows the bracketed pastes in a session's input, whose line breaks
// (\r) a program puts in its input: they are no Enter. A paste can come in several
// writes, cut anywhere, also inside a marker.
//
// An end marker that never comes hides no later Enter for good: a write that is a
// lone \r is the Enter key and ends the paste, and so does a write that starts
// more than pasteGap after the last one ended.
//
// The zero value is ready to use. Guarded by Session.mu.
type pasteInput struct {
	in   bool
	cut  []byte    // the start of a marker, when the last write ended in one
	last time.Time // when the last write began, or ended (wrote)
}

// lineBreaks reports whether p, written at now, has a \r and a \n outside a paste.
func (t *pasteInput) lineBreaks(now time.Time, p []byte) (cr, lf bool) {
	if now.Sub(t.last) > pasteGap || string(p) == "\r" {
		t.in, t.cut = false, nil
	}
	t.last = now
	if len(t.cut) > 0 {
		p = append(t.cut, p...)
		t.cut = nil
	}
	for {
		marker := pasteStart
		if t.in {
			marker = pasteEnd
		}
		at := bytes.Index(p, marker)
		if !t.in {
			keys := p
			if at >= 0 {
				keys = p[:at]
			}
			cr = cr || bytes.IndexByte(keys, '\r') >= 0
			lf = lf || bytes.IndexByte(keys, '\n') >= 0
		}
		if at < 0 {
			t.cut = startOf(marker, p)
			return cr, lf
		}
		p = p[at+len(marker):]
		t.in = !t.in
	}
}

// wrote records that the write lineBreaks looked at has ended: a program that
// reads a long paste slowly holds the writer, and that is no pause in the paste.
func (t *pasteInput) wrote(now time.Time) { t.last = now }

// startOf returns a copy of the start of marker that p ends in, nil for none.
func startOf(marker, p []byte) []byte {
	for n := min(len(marker)-1, len(p)); n > 0; n-- {
		if bytes.HasSuffix(p, marker[:n]) {
			return bytes.Clone(marker[:n])
		}
	}
	return nil
}

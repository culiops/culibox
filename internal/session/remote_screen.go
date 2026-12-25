package session

import (
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"golang.org/x/text/unicode/norm"
	"golang.org/x/text/width"
)

// screen is what a terminal shows, for a program that draws by position. It knows
// only what such a program sends (measured on Claude Code): on anything else it is
// lost, and a lost screen shows nothing.
type screen struct {
	cells    [][]string // "" behind a wide character
	row, col int
	lost     bool
}

// clearScreen starts a whole repaint.
const clearScreen = "\x1b[2J"

// screenAfter is the rows on the screen after output, counted from its last whole
// repaint; ok is false when there is none, or the output says something screen
// does not know, or it ends in the middle of a sequence.
func screenAfter(output []byte, rows, cols int) (lines []string, ok bool) {
	out := string(output)
	i := strings.LastIndex(out, clearScreen)
	if i < 0 || rows < 1 || cols < 1 || rows > 1000 || cols > 2000 || !utf8.ValidString(out[i:]) {
		return nil, false
	}
	s := screen{row: -1} // where the cursor stands is known once it is set
	for range rows {
		s.cells = append(s.cells, slices.Repeat([]string{" "}, cols))
	}
	for rest := out[i:]; rest != "" && !s.lost; {
		if n := s.sequence(rest); n > 0 {
			rest = rest[n:]
			continue
		}
		r, n := utf8.DecodeRuneInString(rest)
		s.put(r)
		rest = rest[n:]
	}
	if s.lost {
		return nil, false
	}
	for _, c := range s.cells {
		lines = append(lines, norm.NFC.String(strings.TrimRight(strings.Join(c, ""), " ")))
	}
	return lines, true
}

// put draws one character, or moves the cursor for a control character.
func (s *screen) put(r rune) {
	rows, cols := len(s.cells), len(s.cells[0])
	switch {
	case r == '\a':
		return
	case s.row < 0:
		s.lost = true
		return
	case r == '\r':
		s.col = 0
		return
	case r == '\n':
		s.down()
		return
	case r == '\b':
		s.col = max(min(s.col, cols-1)-1, 0)
		return
	case r < ' ' || r == 0x7f:
		s.lost = true
		return
	}
	w := columns(string(r))
	if w == 0 { // goes on the character before it
		if s.col == 0 {
			s.lost = true
			return
		}
		c := min(s.col, cols) - 1
		if s.cells[s.row][c] == "" && c > 0 {
			c--
		}
		s.cells[s.row][c] += string(r)
		return
	}
	if s.col+w > cols {
		s.col = 0
		s.down()
	}
	if w > cols || s.row >= rows {
		s.lost = true
		return
	}
	s.cells[s.row][s.col] = string(r)
	if w == 2 {
		s.cells[s.row][s.col+1] = ""
	}
	s.col += w
}

// columns is how many columns text takes.
func columns(text string) (n int) {
	for _, r := range text {
		switch k := width.LookupRune(r).Kind(); {
		case unicode.In(r, unicode.Mn, unicode.Me, unicode.Cf):
		case k == width.EastAsianWide, k == width.EastAsianFullwidth:
			n += 2
		default:
			n++
		}
	}
	return n
}

// down is a line feed: at the last row everything moves up.
func (s *screen) down() {
	if s.row < len(s.cells)-1 {
		s.row++
		return
	}
	s.cells = append(s.cells[1:], slices.Repeat([]string{" "}, len(s.cells[0])))
}

// sequence takes the control sequence that rest starts with and gives its length,
// 0 when it starts with none.
func (s *screen) sequence(rest string) int {
	if rest[0] != 0x1b {
		return 0
	}
	at := claudeEscapes.FindStringIndex(rest)
	if at == nil || at[0] != 0 {
		s.lost = true // cut off
		return len(rest)
	}
	seq := rest[:at[1]]
	if seq[1] == ']' { // a title, a link
		return len(seq)
	}
	if seq[1] != '[' || len(seq) < 3 {
		s.lost = true
		return len(seq)
	}
	args, final := seq[2:len(seq)-1], seq[len(seq)-1]
	rows, cols := len(s.cells), len(s.cells[0])
	switch {
	case final == 'm' && !strings.ContainsAny(args, " !\"#$%&'()*+,-./"):
		return len(seq)
	case (final == 'h' || final == 'l') && strings.HasPrefix(args, "?") && !strings.Contains(args, "47") && !strings.Contains(args, "104"):
		return len(seq) // modes, but not the switch to another screen
	}
	var n [2]int
	for i, a := range strings.Split(args, ";") {
		v, err := strconv.Atoi(a)
		if i > 1 || a != "" && err != nil || v > 1<<16 {
			s.lost = true
			return len(seq)
		}
		n[i] = v
	}
	if s.row < 0 && final != 'J' && final != 'H' {
		s.lost = true
		return len(seq)
	}
	one := max(n[0], 1)
	switch final {
	case 'H':
		s.row, s.col = min(one, rows)-1, min(max(n[1], 1), cols)-1
	case 'G':
		s.col = min(one, cols) - 1
	case 'A':
		s.row = max(s.row-one, 0)
	case 'B':
		s.row = min(s.row+one, rows-1)
	case 'C':
		s.col = min(s.col+one, cols-1)
	case 'D':
		s.col = max(min(s.col, cols-1)-one, 0)
	case 'K':
		s.erase(s.row, n[0])
	case 'J':
		switch n[0] {
		case 2:
			for r := range rows {
				s.erase(r, 2)
			}
		case 0:
			if s.row < 0 {
				s.lost = true
				return len(seq)
			}
			s.erase(s.row, 0)
			for r := s.row + 1; r < rows; r++ {
				s.erase(r, 2)
			}
		case 3: // what scrolled away
		default:
			s.lost = true
		}
	default:
		s.lost = true
	}
	return len(seq)
}

// erase clears a row: from the cursor on (0), up to it (1) or all of it (2).
func (s *screen) erase(row, how int) {
	from, to := 0, len(s.cells[row])
	switch how {
	case 0:
		from = min(s.col, to)
	case 1:
		to = min(s.col+1, to)
	case 2:
	default:
		s.lost = true
		return
	}
	for c := from; c < to; c++ {
		s.cells[row][c] = " "
	}
}

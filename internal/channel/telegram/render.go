package telegram

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/culiops/culibox/internal/channel"
)

// form is how a message is written: the first try has only limit set.
type form struct {
	plain bool // no formatting inside the quote
	noURL bool // no button opens a page: its address is a line instead
	limit int  // characters
}

// maxHTML keeps the text field under the 32 KiB the service reads.
const maxHTML = 32000

// render writes a message in the HTML of the Bot API, and the same words as a
// person reads them. Every word of the agent's is inside the one <blockquote>.
func render(m channel.Message, f form) (html, shown string) {
	above, below := []string{}, []string{}
	if t := words(m.Line, 300); t != "" {
		above = append(above, t)
	}
	for _, t := range m.Foot {
		if t = words(t, 300); t != "" {
			below = append(below, t)
		}
	}
	if f.noURL {
		for _, r := range m.Buttons {
			for _, b := range r {
				if b.URL != "" {
					below = append(below, words(b.Text, 64)+": "+words(b.URL, 600))
				}
			}
		}
	}
	title := words(m.Title, 300)
	quote := tidy(m.Quote)

	write := func(quote string, plain bool) (string, string) {
		var w writer
		w.block()
		if title != "" {
			w.open("b")
			w.text(title)
			w.close("b")
		}
		for _, t := range above {
			w.block()
			w.text(t)
		}
		if quote != "" {
			w.block()
			w.open("blockquote")
			if plain {
				w.text(quote)
			} else {
				markdown(&w, quote)
			}
			w.close("blockquote")
		}
		for _, t := range below {
			w.block()
			w.text(t)
		}
		return w.html.String(), w.shown.String()
	}

	fixed, _ := write("", true)
	room := max(f.limit-units(fixed)-1, 200)
	q := quote
	if units(q) > 2*maxText {
		q = cut(quote, room)
	}
	for size := room; ; size = size * 3 / 4 {
		html, shown = write(q, f.plain)
		if len(html) > maxHTML && !f.plain {
			html, shown = write(q, true)
		}
		if size < 50 || (units(shown) <= f.limit && len(html) <= maxHTML) {
			return html, shown
		}
		q = cut(quote, size)
	}
}

func units(t string) int { return len(utf16.Encode([]rune(t))) }

// words is one line of CuliBox's or a name: no line breaks, at most n characters.
func words(t string, n int) string {
	t = strings.Join(strings.Fields(tidy(t)), " ")
	if r := []rune(t); units(t) > n {
		for len(r) > 0 && units(string(r)) > n-1 {
			r = r[:len(r)-1]
		}
		t = strings.TrimSpace(string(r)) + "…"
	}
	return t
}

// tidy makes text safe to show and the same as the service gives it back:
// control characters and those that turn the direction of the text are replaced,
// since they could make words of an agent look as if they stood elsewhere.
func tidy(t string) string {
	t = strings.ReplaceAll(strings.ToValidUTF8(t, "\ufffd"), "\r\n", "\n")
	t = strings.ReplaceAll(t, "\t", "    ")
	t = strings.Map(func(r rune) rune {
		switch {
		case r == '\n':
			return r
		case unicode.IsControl(r), r >= 0x2028 && r <= 0x202e, r >= 0x2066 && r <= 0x2069, r == 0x200e, r == 0x200f, r == 0x061c:
			return '\ufffd'
		case r == 0x333, r == 0x33f, r == 0x30a: // the service takes these out
			return -1
		}
		return r
	}, t)
	return strings.Trim(t, " \n")
}

// cut leaves out the middle of a text: a third of size from its start and the
// rest from its end, on line ends where one is near. A code fence that the cut
// goes through is closed and opened again.
func cut(t string, size int) string {
	if units(t) <= size {
		return t
	}
	size = max(size-60, 20) // the note, and a fence closed and opened
	head, tail := size/3, size-size/3
	a := 0
	for n := 0; a < len(t); {
		r, w := utf8.DecodeRuneInString(t[a:])
		if n += utf16.RuneLen(r); n > head {
			break
		}
		a += w
	}
	b := len(t)
	for n := 0; b > a; {
		r, w := utf8.DecodeLastRuneInString(t[:b])
		if n += utf16.RuneLen(r); n > tail {
			break
		}
		b -= w
	}
	if i := strings.LastIndexByte(t[:a], '\n'); i > 0 && a-i < 200 {
		a = i
	}
	if i := strings.IndexByte(t[b:], '\n'); i >= 0 && i < 200 && b+i+1 < len(t) {
		b += i + 1
	}
	first, last := strings.TrimRight(t[:a], "\n"), t[b:]
	if f := openFence(first); f != "" {
		first += "\n" + f
	}
	if f := openFence(t[:b]); f != "" {
		last = f + "\n" + last
	}
	return first + "\n… " + thousands(utf8.RuneCountInString(t[a:b])) + " characters left out …\n" + last
}

func thousands(n int) string {
	s := strconv.Itoa(n)
	for i := len(s) - 3; i > 0; i -= 3 {
		s = s[:i] + "," + s[i:]
	}
	return s
}

// writer builds the HTML and the words of it side by side.
type writer struct {
	html, shown strings.Builder
	bold        bool
}

var escape = strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;")

func (w *writer) text(t string) {
	_, _ = escape.WriteString(&w.html, t)
	w.shown.WriteString(t)
}

func (w *writer) open(tag string)  { w.html.WriteString("<" + tag + ">") }
func (w *writer) close(tag string) { w.html.WriteString("</" + tag + ">") }

// block starts a new line, but not at the very start.
func (w *writer) block() {
	if w.shown.Len() > 0 {
		w.html.WriteByte('\n')
		w.shown.WriteByte('\n')
	}
}

// code writes words with a fixed width. Bold may not go around them (the
// manual, "Message entities can be nested").
func (w *writer) code(tag, t string) {
	if t == "" {
		return
	}
	if w.bold {
		w.close("b")
	}
	w.open(tag)
	w.text(t)
	w.close(tag)
	if w.bold {
		w.open("b")
	}
}

// ---- markdown, as far as the service has a form for it

var (
	fenceLine = regexp.MustCompile("^( *)(`{3,}|~{3,})(.*)$")
	heading   = regexp.MustCompile(`^ {0,3}#{1,6} +(.*?)[ #]*$`)
	ruleLine  = regexp.MustCompile(`^ *\|? *:?-+:? *(\| *:?-+:? *)*\|? *$`)
)

// fence reads a line that opens a code block.
func fence(line string) (indent int, mark string, ok bool) {
	m := fenceLine.FindStringSubmatch(line)
	if m == nil || (m[2][0] == '`' && strings.Contains(m[3], "`")) {
		return 0, "", false
	}
	return len(m[1]), m[2], true
}

// closes reports whether line ends a code block that mark opened.
func closes(line, mark string) bool {
	t := strings.TrimSpace(line)
	return len(t) >= len(mark) && strings.Trim(t, mark[:1]) == ""
}

// openFence is the mark of the code block that is open at the end of t, or "".
func openFence(t string) string {
	open := ""
	for line := range strings.SplitSeq(t, "\n") {
		if open != "" {
			if closes(line, open) {
				open = ""
			}
		} else if _, mark, ok := fence(line); ok {
			open = mark
		}
	}
	return open
}

// markdown writes an agent's text. What is not known stays as it is, escaped.
func markdown(w *writer, t string) {
	lines := strings.Split(t, "\n")
	first := true
	next := func() {
		if !first {
			w.html.WriteByte('\n')
			w.shown.WriteByte('\n')
		}
		first = false
	}
	for i := 0; i < len(lines); i++ {
		if indent, mark, ok := fence(lines[i]); ok {
			var code []string
			for i++; i < len(lines) && !closes(lines[i], mark); i++ {
				code = append(code, unindent(lines[i], indent))
			}
			if t := strings.TrimRight(strings.Join(code, "\n"), "\n "); t != "" {
				next()
				w.code("pre", t)
			}
			continue
		}
		if i+1 < len(lines) && strings.Contains(lines[i], "|") && strings.Contains(lines[i+1], "|") && ruleLine.MatchString(lines[i+1]) {
			rows := [][]string{cells(lines[i])}
			for i += 2; i < len(lines) && strings.Contains(lines[i], "|"); i++ {
				rows = append(rows, cells(lines[i]))
			}
			i--
			next()
			w.code("pre", table(rows))
			continue
		}
		next()
		if m := heading.FindStringSubmatch(lines[i]); m != nil {
			bold(w, m[1])
			continue
		}
		inline(w, lines[i])
	}
}

func unindent(line string, n int) string {
	for n > 0 && strings.HasPrefix(line, " ") {
		line, n = line[1:], n-1
	}
	return line
}

func bold(w *writer, t string) {
	if w.bold || t == "" {
		inline(w, t)
		return
	}
	w.open("b")
	w.bold = true
	inline(w, t)
	w.bold = false
	w.close("b")
}

// inline writes one line: code, bold and links. A link shows its address beside
// its words, never behind them.
func inline(w *writer, t string) {
	for len(t) > 0 {
		i := strings.IndexAny(t, "`*[!\\")
		if i < 0 {
			w.text(t)
			return
		}
		w.text(t[:i])
		t = t[i:]
		switch {
		case t[0] == '\\' && len(t) > 1 && strings.IndexByte("\\`*_[]()#|!<>~", t[1]) >= 0:
			w.text(t[1:2])
			t = t[2:]
			continue
		case t[0] == '`':
			n := len(t) - len(strings.TrimLeft(t, "`"))
			if end := closing(t[n:], n); end >= 0 {
				code := t[n : n+end]
				if s := strings.TrimSpace(code); s != "" && strings.HasPrefix(code, " ") && strings.HasSuffix(code, " ") {
					code = code[1 : len(code)-1]
				}
				w.code("code", code)
				t = t[2*n+end:]
			} else {
				w.text(t[:n])
				t = t[n:]
			}
			continue
		case strings.HasPrefix(t, "**"):
			if end := boldEnd(t[2:]); end > 0 {
				bold(w, t[2:2+end])
				t = t[4+end:]
				continue
			}
			w.text("**")
			t = t[2:]
			continue
		case t[0] == '[' || strings.HasPrefix(t, "!["):
			if label, addr, n := link(t[strings.IndexByte(t, '['):]); n > 0 {
				if label = strings.TrimSpace(label); label != "" && label != addr {
					inline(w, label)
					w.text(" (" + addr + ")")
				} else {
					w.text(addr)
				}
				t = t[strings.IndexByte(t, '[')+n:]
				continue
			}
		}
		w.text(t[:1])
		t = t[1:]
	}
}

// closing finds a run of exactly n backticks.
func closing(t string, n int) int {
	for i := 0; i < len(t); {
		if t[i] != '`' {
			i++
			continue
		}
		run := len(t[i:]) - len(strings.TrimLeft(t[i:], "`"))
		if run == n {
			return i
		}
		i += run
	}
	return -1
}

// boldEnd finds the ** that ends bold words, outside code. Between spaces it is
// not one ("2 ** 3").
func boldEnd(t string) int {
	if t == "" || t[0] == ' ' {
		return -1
	}
	for i := 0; i < len(t); i++ {
		switch {
		case t[i] == '`':
			n := len(t[i:]) - len(strings.TrimLeft(t[i:], "`"))
			if end := closing(t[i+n:], n); end >= 0 {
				i += 2*n + end - 1
			} else {
				i += n - 1
			}
		case strings.HasPrefix(t[i:], "**") && i > 0 && t[i-1] != ' ':
			return i
		}
	}
	return -1
}

// link reads "[words](address)" at the start of t and says how long it is.
func link(t string) (label, addr string, n int) {
	depth, end := 0, -1
	for i := 0; i < len(t) && end < 0; i++ {
		switch t[i] {
		case '[':
			depth++
		case ']':
			if depth--; depth == 0 {
				end = i
			}
		}
	}
	if end < 0 || !strings.HasPrefix(t[end:], "](") {
		return "", "", 0
	}
	depth = 0
	for i := end + 1; i < len(t); i++ {
		switch t[i] {
		case '(':
			depth++
		case ')':
			if depth--; depth == 0 {
				addr = strings.TrimSpace(t[end+2 : i])
				return t[1:end], addr, i + 1
			}
		}
	}
	return "", "", 0
}

// cells are the columns of one line of a table, without their formatting.
func cells(line string) []string {
	line = strings.ReplaceAll(strings.TrimSpace(line), `\|`, "\x00")
	line = strings.TrimSuffix(strings.TrimPrefix(line, "|"), "|")
	var out []string
	for c := range strings.SplitSeq(line, "|") {
		var w writer
		inline(&w, strings.TrimSpace(strings.ReplaceAll(c, "\x00", "|")))
		out = append(out, w.shown.String())
	}
	return out
}

// tableWidth is what a phone shows of fixed-width text without breaking lines,
// roughly. A wider table is not lined up: that would only make it longer.
const tableWidth = 48

func table(rows [][]string) string {
	var width []int
	for _, r := range rows {
		for i, c := range r {
			if i == len(width) {
				width = append(width, 0)
			}
			width[i] = max(width[i], utf8.RuneCountInString(c))
		}
	}
	total := 3 * (len(width) - 1)
	for _, n := range width {
		total += n
	}
	var b strings.Builder
	for k, r := range rows {
		if k > 0 {
			b.WriteByte('\n')
		}
		line := ""
		for i, c := range r {
			if i > 0 {
				line += " | "
			}
			if total <= tableWidth {
				c = fmt.Sprintf("%-*s", width[i], c)
			}
			line += c
		}
		b.WriteString(strings.TrimRight(line, " "))
		if k == 0 && total <= tableWidth {
			b.WriteString("\n" + strings.Repeat("-", total))
		}
	}
	return b.String()
}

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

// render writes a message in the HTML of the Bot API, and the same words as the
// service will give them back. Every word of the agent's is inside the one
// <blockquote>.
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

	write := func(quote string, plain, tight bool) (string, string) {
		var h, s strings.Builder
		line := func(html, shown string) {
			if s.Len() > 0 {
				h.WriteByte('\n')
				s.WriteByte('\n')
			}
			h.WriteString(html)
			s.WriteString(shown)
		}
		if title != "" {
			line("<b>"+escape.Replace(title)+"</b>", title)
		}
		for _, t := range above {
			line(escape.Replace(t), t)
		}
		if quote != "" {
			w := writer{tight: tight}
			if plain {
				w.text(quote)
			} else {
				markdown(&w, quote)
			}
			w.untap(plain)
			line("<blockquote>"+w.html()+"</blockquote>", w.shown())
		}
		for _, t := range below {
			line(escape.Replace(t), t)
		}
		return h.String(), strings.TrimRight(s.String(), " \n") // as the service trims it
	}

	fixed, _ := write("", true, false)
	size := max(f.limit-units(fixed)-1, 200)
	quote, tight := tidy(m.Quote, 4), false
	q := quote
	for first := true; ; first = false {
		if huge := units(q) > 2*maxText; !huge {
			html, shown = write(q, f.plain, tight)
			if len(html) > maxHTML && !f.plain {
				html, shown = write(q, true, tight)
			}
			if size < 50 || (units(shown) <= f.limit && len(html) <= maxHTML) {
				return html, shown
			}
		}
		if first {
			// Lined-up tables and wide tabs may be all that is too much. Without
			// them no text gets longer than it came, and the core has counted that.
			quote, tight = tidy(m.Quote, 1), true
			q = quote
			continue
		}
		q = cut(quote, size)
		size = size * 3 / 4
	}
}

func units(t string) int { return len(utf16.Encode([]rune(t))) }

// words is one line of CuliBox's or a name: no line breaks, at most n characters.
func words(t string, n int) string {
	t = strings.Join(strings.Fields(tidy(t, 1)), " ")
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
// since they could make words of an agent look as if they stood elsewhere. A tab
// becomes so many spaces.
func tidy(t string, tab int) string {
	t = strings.ReplaceAll(strings.ToValidUTF8(t, "\ufffd"), "\r\n", "\n")
	t = strings.ReplaceAll(t, "\t", strings.Repeat(" ", tab))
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

// run is a piece of a quote in one form: "", "b", "code" or "pre". Bold and code
// are never around each other (the manual, "Message entities can be nested").
type run struct{ tag, text string }

// writer collects the pieces of a quote.
type writer struct {
	runs  []run
	bold  bool
	tight bool // tables are not lined up
}

var escape = strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;")

func (w *writer) text(t string) {
	tag := ""
	if w.bold {
		tag = "b"
	}
	if n := len(w.runs); n > 0 && w.runs[n-1].tag == tag {
		w.runs[n-1].text += t
	} else if t != "" {
		w.runs = append(w.runs, run{tag, t})
	}
}

// code writes words with a fixed width.
func (w *writer) code(tag, t string) {
	if t != "" {
		w.runs = append(w.runs, run{tag, t})
	}
}

func (w *writer) shown() string {
	var b strings.Builder
	for _, r := range w.runs {
		b.WriteString(r.text)
	}
	return b.String()
}

func (w *writer) html() string {
	var b strings.Builder
	for _, r := range w.runs {
		if r.tag == "" {
			b.WriteString(escape.Replace(r.text))
		} else {
			b.WriteString("<" + r.tag + ">" + escape.Replace(r.text) + "</" + r.tag + ">")
		}
	}
	return b.String()
}

// untap keeps the service from making buttons of an agent's words: a tap on
// "/pause" would send that command as the person's own. In code nothing is made
// of them. Where the quote has no formatting, an invisible joiner parts the sign
// from the word.
func (w *writer) untap(plain bool) {
	var out []run
	marks := tappable(w.shown())
	at := 0
	for _, r := range w.runs {
		end := at + len(r.text)
		for at < end {
			for len(marks) > 0 && marks[0][1] <= at {
				marks = marks[1:]
			}
			stop, in := end, false
			if len(marks) > 0 && marks[0][0] < end {
				if in = marks[0][0] <= at; in {
					stop = min(end, marks[0][1])
				} else {
					stop = marks[0][0]
				}
			}
			p := run{r.tag, r.text[len(r.text)-(end-at) : len(r.text)-(end-stop)]}
			if in && (r.tag == "" || r.tag == "b") {
				if plain {
					if at == marks[0][0] {
						p.text = p.text[:1] + "\u2060" + p.text[1:]
					}
				} else {
					p.tag = "code"
				}
			}
			out = append(out, p)
			at = stop
		}
	}
	w.runs = out
}

// tappable finds "/word", "/word@bot" and "@name" where the service would: not
// after a letter or a digit, and not as a part of a path or a tag.
func tappable(t string) (marks [][2]int) {
	ascii := func(i int) int {
		for i < len(t) && (t[i] == '_' || t[i]|0x20 >= 'a' && t[i]|0x20 <= 'z' || t[i] >= '0' && t[i] <= '9') {
			i++
		}
		return i
	}
	for i := 0; i < len(t); i++ {
		if t[i] != '/' && t[i] != '@' {
			continue
		}
		prev, _ := utf8.DecodeLastRuneInString(t[:i])
		end := ascii(i + 1)
		if t[i] == '/' && end < len(t) && t[end] == '@' {
			end = ascii(end + 1)
		}
		next, _ := utf8.DecodeRuneInString(t[end:])
		switch {
		case end == i+1, i > 0 && wordRune(prev), end < len(t) && wordRune(next):
			continue
		case t[i] == '/' && (i > 0 && strings.ContainsRune("/<>", prev) || end < len(t) && strings.ContainsRune("/<>", next)):
			continue
		case t[i] == '@' && strings.Contains(t[strings.LastIndexAny(t[:i], " \n")+1:i], "://"):
			continue // part of an address, which stays whole
		}
		marks = append(marks, [2]int{i, end})
		i = end - 1
	}
	return marks
}

func wordRune(r rune) bool { return r == '_' || unicode.IsLetter(r) || unicode.IsNumber(r) }

// ---- markdown, as far as the service has a form for it

var (
	fenceLine = regexp.MustCompile("^( *)(`{3,}|~{3,})(.*)$")
	heading   = regexp.MustCompile(`^ {0,3}#{1,6} +(.*?)(?: +#+)? *$`)
	language  = regexp.MustCompile(`^[\w.+#-]{0,20}$`)
	ruleLine  = regexp.MustCompile(`^ *\|? *:?-+:? *(\| *:?-+:? *)*\|? *$`)
)

// fence reads a line that opens a code block. info is what stands behind the
// mark: the language, or words that must not get lost.
func fence(line string) (indent int, mark, info string, ok bool) {
	m := fenceLine.FindStringSubmatch(line)
	if m == nil || (m[2][0] == '`' && strings.Contains(m[3], "`")) {
		return 0, "", "", false
	}
	return len(m[1]), m[2], strings.TrimSpace(m[3]), true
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
		} else if _, mark, _, ok := fence(line); ok {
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
			w.text("\n")
		}
		first = false
	}
	for i := 0; i < len(lines); i++ {
		if indent, mark, info, ok := fence(lines[i]); ok {
			var code []string
			if !language.MatchString(info) {
				code = append(code, info)
			}
			for i++; i < len(lines) && !closes(lines[i], mark); i++ {
				code = append(code, unindent(lines[i], indent))
			}
			if t := strings.TrimRight(strings.Join(code, "\n"), "\n "); t != "" || info != "" {
				if t == "" {
					t = info // one word and nothing under it: not a language then
				}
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
			w.code("pre", table(rows, w.tight))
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
	w.bold = true
	inline(w, t)
	w.bold = false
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
		out = append(out, w.shown())
	}
	return out
}

// tableWidth is what a phone shows of fixed-width text without breaking lines,
// roughly. A wider table is not lined up: that would only make it longer.
const tableWidth = 48

func table(rows [][]string, tight bool) string {
	if tight {
		var lines []string
		for _, r := range rows {
			lines = append(lines, strings.Join(r, "|"))
		}
		return strings.Join(lines, "\n")
	}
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

package runner

import (
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/culiops/culibox/internal/apps/stepbox"
)

const tailTok = "tok_ABCDEFGH12345678"

// leaks says whether any 4-byte piece of the token is in s: a token cut by a
// window must not leave a half behind either.
func leaks(s, token string) bool {
	for i := 0; i+4 <= len(token); i++ {
		if strings.Contains(s, token[i:i+4]) {
			return true
		}
	}
	return false
}

func TestStderrTail(t *testing.T) {
	cli := "Error: --json-schema is not a valid JSON Schema: strict mode: unknown keyword: \"foo\"\n"
	cases := []struct {
		name   string
		stderr string
		cut    bool
		want   string
	}{
		{"the CLI's message", cli, false, `Error: --json-schema is not a valid JSON Schema: strict mode: unknown keyword: "foo"`},
		{"empty", "", false, ""},
		{"only blanks and newlines", " \n\n\t\r\n", false, ""},
		{"lines joined", "one\ntwo\n\nthree\n", false, "one | two | three"},
		{"carriage returns split lines", "10%\r20%\r30%\n", false, "10% | 20% | 30%"},
		{"trimmed", "  a  \n\t b \n", false, "a | b"},
		{"ANSI colour and cursor codes removed", "\x1b[31mError:\x1b[0m bad \x1b[2K\x1b[1G thing\n", false, "Error: bad  thing"},
		{"OSC title removed", "\x1b]0;title\x07Error: x\n", false, "Error: x"},
		// An escape that never ends must not eat the lines after it.
		{"unterminated OSC stops at its line", "\x1b]0;title\nError: the real cause\n", false, "Error: the real cause"},
		{"unterminated OSC at the end of the text", "Error: a\n\x1b]0;title", false, "Error: a"},
		{"OSC ended by ST removed", "\x1b]0;title\x1b\\Error: x\n", false, "Error: x"},
		{"line and paragraph separators break lines", "a\u2028b\u2029c\u0085d\n", false, "a | b | c | d"},
		{"control characters removed", "a\x00b\x07c\x7fd\u009be\n", false, "abcde"},
		{"bidi override removed", "ok \u202eevil\n", false, "ok evil"},
		{"invalid UTF-8 replaced", "a\xffb\n", false, "a�b"},
		{"cut by the stepbox window: the broken first line goes", "ken-half 123\nError: the cause\n", true, "Error: the cause"},
		{"cut by the window with no newline left: nothing", "ken-half 123", true, ""},
		{"not cut: the first line stays", "ken-half 123\nError: the cause\n", false, "ken-half 123 | Error: the cause"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := stderrTail(c.stderr, c.cut, "", 400); got != c.want {
				t.Fatalf("got %q, want %q", got, c.want)
			}
		})
	}
}

func TestStderrTailTokenNeverShows(t *testing.T) {
	cases := []struct {
		name   string
		stderr string
		cut    bool
	}{
		{"alone on the last line", "Error: bad login\n" + tailTok + "\n", false},
		{"alone, no newline", "Error: bad login\n" + tailTok, false},
		{"in the middle of a long stderr", strings.Repeat("noise line\n", 200) + "using " + tailTok + " now\n" + strings.Repeat("more noise\n", 200) + "Error: end\n", false},
		{"twice on a line", tailTok + tailTok + "\n", false},
		{"split by ANSI codes (caught: codes go before the token is looked for)", "Error: " + tailTok[:8] + "\x1b[0m" + tailTok[8:] + "\n", false},
		// The stepbox window starts inside the token: the half goes with its line.
		{"straddling the stepbox window start", tailTok[9:] + " rest of that line\nError: end\n", true},
		{"straddling the window start, token on the next line too", tailTok[9:] + "\nkey " + tailTok + "\nError: end\n", true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := stderrTail(c.stderr, c.cut, tailTok, 400)
			if leaks(got, tailTok) {
				t.Fatalf("the tail shows the token: %q", got)
			}
			if got == "" {
				t.Fatal("the tail is empty, want the rest")
			}
		})
	}
}

// The token sits at every offset around the 400-byte cut: whole, cut in half,
// or just past it. It is taken out before the tail is cut, so no piece shows.
func TestStderrTailTokenAtTheMaxCut(t *testing.T) {
	const max = 400
	for pad := 0; pad < max+len(tailTok); pad++ {
		// Short lines, so the cut falls where it falls; the token's line is the
		// one the cut lands in for some pad.
		stderr := "key " + tailTok + " end\n" + strings.Repeat("x", pad) + "\nlast line\n"
		got := stderrTail(stderr, false, tailTok, max)
		if leaks(got, tailTok) {
			t.Fatalf("pad %d: %q", pad, got)
		}
		if len(got) > max {
			t.Fatalf("pad %d: %d bytes, over %d", pad, len(got), max)
		}
	}
	// Same, with the token on a line the tail keeps whole.
	got := stderrTail("a\n"+strings.Repeat("y", 300)+"\nkey "+tailTok+"\n", false, tailTok, max)
	if leaks(got, tailTok) || !strings.Contains(got, "key [redacted]") {
		t.Fatalf("got %q", got)
	}
}

func TestStderrTailBounded(t *testing.T) {
	// Many lines: the last ones are kept whole, the line the cut lands in goes.
	var b strings.Builder
	for i := 0; i < 100; i++ {
		b.WriteString("line number " + strings.Repeat("z", i%7) + "\n")
	}
	b.WriteString("Error: final cause\n")
	got := stderrTail(b.String(), false, "", 400)
	if len(got) > 400 || !strings.HasSuffix(got, "Error: final cause") {
		t.Fatalf("%d bytes: %q", len(got), got)
	}
	if strings.HasPrefix(got, "ne number") || strings.HasPrefix(got, "umber") {
		t.Fatalf("starts in a broken line: %q", got)
	}
	// One line longer than the max: its last max bytes, not nothing.
	got = stderrTail("Error: "+strings.Repeat("a", 1000)+" THE-END\n", false, "", 400)
	if len(got) != 400 || !strings.HasSuffix(got, "THE-END") {
		t.Fatalf("%d bytes: %q", len(got), got)
	}
	// The same long line with a real token in it, the 400-byte cut walking
	// through the token (and through its replacement): no piece of it shows.
	for tail := 0; tail <= 450; tail++ {
		line := "Error: " + strings.Repeat("a", 700) + " " + tailTok + " " + strings.Repeat("b", tail) + "\n"
		got := stderrTail(line, false, tailTok, 400)
		if leaks(got, tailTok) || len(got) > 400 || got == "" {
			t.Fatalf("tail %d: %d bytes: %q", tail, len(got), got)
		}
	}
	// Over the stepbox cap (64 KiB of noise ahead): still the end.
	got = stderrTail(strings.Repeat("noise\n", 20000)+"Error: end\n", true, "", 400)
	if len(got) > 400 || !strings.HasSuffix(got, "Error: end") {
		t.Fatalf("%d bytes: %q", len(got), got)
	}
}

// The cut never splits a rune, wherever it lands.
func TestStderrTailRuneAtTheCut(t *testing.T) {
	const max = 400
	for pad := 0; pad < 8; pad++ {
		// One long line of 3-byte runes, so the cut lands in a rune at some pad.
		line := strings.Repeat("a", pad) + strings.Repeat("€", 300) + "\n"
		got := stderrTail(line, false, "", max)
		if !utf8.ValidString(got) || strings.ContainsRune(got, utf8.RuneError) {
			t.Fatalf("pad %d: split rune in %q", pad, got)
		}
		if len(got) > max || len(got) < max-3 {
			t.Fatalf("pad %d: %d bytes", pad, len(got))
		}
	}
	// A 4-byte rune at the start of a window the stepbox cut.
	got := stderrTail("\xf0\x9f\x98\nError: x\n", true, "", max)
	if got != "Error: x" {
		t.Fatalf("got %q", got)
	}
}

// A reason that carries a tail names it, and only when there is one.
func TestWithStderrTail(t *testing.T) {
	const base = noResultReason
	if got := withStderrTail(base, stepbox.Result{}, "", nil); got != base {
		t.Fatalf("no stderr: %q", got)
	}
	if got := withStderrTail(base, stepbox.Result{Stderr: " \n\x1b[0m\n"}, "", nil); got != base {
		t.Fatalf("blank stderr: %q", got)
	}
	got := withStderrTail(base, stepbox.Result{Stderr: "Error: boom\n"}, "", nil)
	if got != base+"; its last error output: Error: boom" {
		t.Fatalf("got %q", got)
	}
}

// The window cut may land in a line that any of the splitter's separators ends:
// the broken first line goes up to the first separator of any kind.
func TestStderrTailCutDropsToAnySeparator(t *testing.T) {
	for _, sep := range []string{"\r", " ", " ", "\u0085", "\n"} {
		got := stderrTail("ken-half 123"+sep+"Error: the cause"+sep, true, "", 400)
		if got != "Error: the cause" {
			t.Fatalf("separator %q: got %q", sep, got)
		}
	}
	if got := stderrTail("ken-half 123\rstill no newline", true, "", 400); got != "still no newline" {
		t.Fatalf("\\r only: got %q", got)
	}
	if got := stderrTail("ken-half 123", true, "", 400); got != "" {
		t.Fatalf("no separator at all: got %q", got)
	}
}

// The step's egress proxy URL carries the step principal's password: if the CLI
// prints it, neither the whole URL nor the password reaches the reason.
func TestWithStderrTailTakesTheProxyCredentialsOut(t *testing.T) {
	const pass = "pw-Zk39sQ81xYtLmN"
	const proxy = "http://step-ab12:" + pass + "@10.0.0.5:3128"
	env := []string{"HTTPS_PROXY=" + proxy, "HTTP_PROXY=" + proxy, "NO_PROXY=localhost", "CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=1"}
	stderr := "Error: connect failed via " + proxy + "\nproxy password " + pass + " refused\nError: end\n"
	got := withStderrTail(noResultReason, stepbox.Result{Stderr: stderr}, "", env)
	for _, bad := range []string{pass, proxy, "step-ab12:"} {
		if strings.Contains(got, bad) {
			t.Fatalf("the reason shows %q: %q", bad, got)
		}
	}
	if !strings.Contains(got, "Error: end") || !strings.Contains(got, "connect failed via [redacted]") {
		t.Fatalf("got %q", got)
	}
	// a password inside a cut window straddling is whole-line dropped; a token still goes too
	got = withStderrTail(noResultReason, stepbox.Result{Stderr: "tok " + tailTok + " " + pass + "\n"}, tailTok, env)
	if strings.Contains(got, pass) || strings.Contains(got, tailTok) {
		t.Fatalf("got %q", got)
	}
}

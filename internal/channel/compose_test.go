package channel

import (
	"strings"
	"testing"
)

func TestClean(t *testing.T) {
	for in, want := range map[string]string{
		"a\u202eb\u200bc":                 "a\ufffdb\ufffdc",
		"tab\there\r\nnext\x1b[31m\u0085": "tab\there\nnext\ufffd[31m\ufffd",
		"👩\u200d💻 ❤\ufe0f\u200d🔥":         "👩\u200d💻 ❤\ufe0f\u200d🔥",
		"a\u200db":                        "a\ufffdb",
		"Xin chào, đã sửa":                "Xin chào, đã sửa",
	} {
		equal(t, in, clean(in), want)
	}
	equal(t, "a name cannot make a line", oneLine("shop\nFinished its turn"), "shop Finished its turn")
	if s := oneLine(strings.Repeat("😀", 300)); units(s) > titleMax {
		t.Errorf("a title of %d", units(s))
	}
}

func TestCut(t *testing.T) {
	short := strings.Repeat("a", quoteMax)
	if s, was := cut(short, quoteMax); was || s != short {
		t.Error("a text that fits was cut")
	}
	s, was := cut(strings.Repeat("0123456789", 850), quoteMax) // 8,500
	if !was || !strings.Contains(s, "\n\n… 5,300 characters left out …\n\n") || units(s) > quoteMax+100 {
		t.Errorf("%d: %s", units(s), s)
	}
	// Whole lines, and a fence that is closed and opened again.
	code := "```go\n" + strings.Repeat("some line of code\n", 400) + "```\nDone."
	s, _ = cut(code, quoteMax)
	head, tail, _ := strings.Cut(s, "\n\n… ")
	if !strings.HasSuffix(head, "code\n```") || !strings.Contains(tail, "…\n\n```go\nsome line") {
		t.Errorf("the fence:\n%s", s)
	}
	if n := units(strings.Repeat("😀", 5000)); n != 10000 {
		t.Errorf("units: %d", n)
	}
	s, _ = cut(strings.Repeat("😀", 5000), quoteMax)
	if units(s) > quoteMax+100 || strings.ContainsRune(s, '\ufffd') {
		t.Error("an emoji was cut in two")
	}
}

func TestParts(t *testing.T) {
	text := strings.Repeat("0123456789\n", 1200) // 13,200
	got := parts(text, quoteMax, moreParts)
	equal(t, "parts", len(got), 4)
	equal(t, "the whole text", strings.Join(got, "\n"), strings.TrimSpace(text))
	got = parts(strings.Repeat(text, 3), quoteMax, moreParts)
	if len(got) != 4 || !strings.HasSuffix(got[3], " characters left out …") {
		t.Errorf("%d parts, the last ends %q", len(got), got[3][len(got[3])-60:])
	}
	for _, p := range parts("```\n"+text+"```", quoteMax, moreParts) {
		if _, marker := fenceAt(p); marker != "" || !strings.HasPrefix(p, "```\n") || units(p) > quoteMax {
			t.Errorf("a part of %d with an open fence", units(p))
		}
	}
}

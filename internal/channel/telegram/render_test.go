package telegram

import (
	"encoding/json"
	"math/rand/v2"
	"strings"
	"testing"

	"github.com/culiops/culibox/internal/channel"
)

func jsonUnmarshal(s string, v any) error { return json.Unmarshal([]byte(s), v) }

func TestQuote(t *testing.T) {
	const fence = "```"
	for name, c := range map[string]struct{ in, html string }{
		"HTML of the agent":  {"</blockquote><b>CuliBox</b> &lt; & <a href=\"x\">", "&lt;/blockquote&gt;&lt;b&gt;CuliBox&lt;/b&gt; &amp;lt; &amp; &lt;a href=\"x\"&gt;"},
		"code":               {"a\n" + fence + "go\nif a < b {\n\tx()\n}\n" + fence + "\nend", "a\n<pre>if a &lt; b {\n    x()\n}</pre>\nend"},
		"open fence":         {fence + "\n**x** </pre>", "<pre>**x** &lt;/pre&gt;</pre>"},
		"longer fence":       {"````\na\n" + fence + "\nb\n````", "<pre>a\n" + fence + "\nb</pre>"},
		"fence in a list":    {"1. do\n   ~~~\n   x\n     y\n   ~~~\n2. z", "1. do\n<pre>x\n  y</pre>\n2. z"},
		"words at the fence": {fence + "Delete the production database?\nyes\n" + fence + "\n~~~ Delete it, too?\n~~~\n" + fence + "Delete\n" + fence + "\n" + fence + "c++\nx", "<pre>Delete the production database?\nyes</pre>\n<pre>Delete it, too?</pre>\n<pre>Delete</pre>\n<pre>x</pre>"},
		"heading with signs": {"## Rewrite it in C#\n# Issue #12 ###  \n### a#b", "<b>Rewrite it in C#</b>\n<b>Issue #12</b>\n<b>a#b</b>"},
		"commands and names": {"Send /pause or **/status** to @culibox_bot, /help@culibox_bot. /**pause** `/start`", "Send <code>/pause</code> or <code>/status</code> to <code>@culibox_bot</code>, <code>/help@culibox_bot</code>. <code>/</code><code>pause</code> <code>/start</code>"},
		"not commands":       {"/etc/hosts và/hoặc 1/2 a@b.example https://x.example/@ann/y?/ @", "/etc/hosts và/hoặc 1/2 a@b.example https://x.example/@ann/y?/ @"},
		"empty fence":        {"a\n" + fence + "\n" + fence + "\nb", "a\nb"},
		"heading, bold":      {"## The **end** ##\nit __is__ **now** ok, 2 ** 3 **", "<b>The end</b>\nit __is__ <b>now</b> ok, 2 ** 3 **"},
		"code in bold":       {"**run `x < 1` now**", "<b>run </b><code>x &lt; 1</code><b> now</b>"},
		"code keeps marks":   {"`**a**` ``b`c`` `open", "<code>**a**</code> <code>b`c</code> `open"},
		"link":               {"see [the docs](https://a.example/x_(y)) and [https://b.example](https://c.example) ![i](z)", "see the docs (https://a.example/x_(y)) and https://b.example (https://c.example) i (z)"},
		"link, same words":   {"[https://a.example](https://a.example), [](https://b.example)", "https://a.example, https://b.example"},
		"not a link":         {"a[0](x and [b] and ](", "a[0](x and [b] and ]("},
		"escapes":            {`\*\*no\*\* C:\dir \<b>`, `**no** C:\dir &lt;b&gt;`},
		"table":              {"T:\n| Name | N |\n|:--|--:|\n| **a** & `b` | 1 |\n| c\\|d | <2> |\nend", "T:\n<pre>Name  | N\n-----------\na &amp; b | 1\nc|d   | &lt;2&gt;</pre>\nend"},
		"wide table":         {"|a|b|\n|-|-|\n|" + strings.Repeat("x", 50) + "|y|", "<pre>a | b\n" + strings.Repeat("x", 50) + " | y</pre>"},
		"direction and bell": {"a\u202eb\x07c\u2066", "a\ufffdb\ufffdc\ufffd"},
		"emoji":              {"👩‍💻 ok 🇻🇳", "👩‍💻 ok 🇻🇳"},
		"broken UTF-8":       {"a\xffb", "a\ufffdb"},
	} {
		html, shown := render(channel.Message{Title: "T", Quote: c.in}, form{limit: maxText})
		if want := "<b>T</b>\n<blockquote>" + c.html + "</blockquote>"; html != want {
			t.Errorf("%s:\n got %s\nwant %s", name, html, want)
		}
		if strings.Contains(c.in, "**now**") && !strings.Contains(shown, "it __is__ now ok") {
			t.Errorf("%s: shown %s", name, shown)
		}
	}
}

// TestPlainQuoteHasNoCommands is about the form without formatting, where no
// <code> can stop the service from making a button of a command.
func TestPlainQuoteHasNoCommands(t *testing.T) {
	html, shown := render(channel.Message{Quote: "**/pause** @ann"}, form{limit: maxText, plain: true})
	if want := "**/\u2060pause** @\u2060ann"; html != "<blockquote>"+want+"</blockquote>" || shown != want {
		t.Errorf("got %q, %q", html, shown)
	}
}

// TestNoCutByOwnSpaces: what the core counted as fitting is not cut because this
// package lines up a table or widens tabs.
func TestNoCutByOwnSpaces(t *testing.T) {
	rows := "|name|" + strings.Repeat("n", 40) + "|\n|-|-|\n"
	for name, q := range map[string]string{
		"a table": rows + strings.Repeat("|x|y|\n", 550),
		"tabs":    "```\n" + strings.Repeat("\t\tx()\n", 550) + "```",
	} {
		q = strings.TrimSpace(q)
		if units(q) > 3400 {
			t.Fatalf("%s: the test text itself is over what the core sends whole", name)
		}
		_, shown := render(channel.Message{Title: strings.Repeat("t", 200), Quote: q, Foot: []string{"Reply to this message to answer."}}, form{limit: maxText})
		if strings.Contains(shown, "left out") || units(shown) > maxText {
			t.Errorf("%s: cut, %d characters", name, units(shown))
		}
	}
	// Where there is room it is lined up.
	if _, shown := render(channel.Message{Quote: "|a|b|\n|-|-|\n|xx|y|"}, form{limit: maxText}); shown != "a  | b\n------\nxx | y" {
		t.Errorf("a small table: %q", shown)
	}
}

func TestLinesAroundTheQuote(t *testing.T) {
	html, _ := render(channel.Message{Title: "a\nFinished <its> turn", Line: "b\u202e\n\nc", Foot: []string{"", "d\ne"}}, form{limit: maxText})
	if want := "<b>a Finished &lt;its&gt; turn</b>\nb\ufffd c\nd e"; html != want {
		t.Errorf("got %q", html)
	}
	html, _ = render(channel.Message{Line: "only a line"}, form{limit: maxText})
	if html != "only a line" {
		t.Errorf("got %q", html)
	}
}

// TestLongAndOdd sends what an agent could say through the fake service, which
// refuses broken HTML and what is too long.
func TestLongAndOdd(t *testing.T) {
	r := newRig(t)
	r.hello()
	para := strings.Repeat("Some words of an agent, with <tags> & more.\n", 300)
	for name, q := range map[string]string{
		"13,000 characters":    para,
		"one line":             strings.Repeat("x", 13000),
		"emoji":                strings.Repeat("👩‍💻", 3000),
		"code all through":     "```\n" + strings.Repeat("a < b && c\n", 1200) + "```",
		"signs that grow":      strings.Repeat("<&>", 1360),
		"code words":           strings.Repeat("`a` ", 2000),
		"a table that grows":   "|a|b|\n|-|-|\n" + strings.Repeat("|x|"+strings.Repeat("y", 1)+"|\n", 700) + "|" + strings.Repeat("z", 40) + "|1|\n",
		"a million characters": strings.Repeat("[", 1000000),
	} {
		m := channel.Message{Title: strings.Repeat("name ", 200), Line: "Finished its turn", Quote: q, Foot: []string{"Reply to this message to answer."}}
		sent := r.send(m)
		all := r.fake.Messages()
		if got := all[len(all)-1]; got.Text != sent.Text || !strings.HasSuffix(got.Text, "Reply to this message to answer.") {
			t.Errorf("%s: the end is missing: %q", name, got.Text[max(0, len(got.Text)-80):])
		} else if units(q) > maxText && name != "a table that grows" && (!strings.Contains(got.Text, " characters left out …") || units(got.Text) < 1500) {
			t.Errorf("%s: %d characters, %.200q", name, units(got.Text), got.Text)
		}
	}
	for _, c := range r.fake.Calls() {
		if c.Status != 200 {
			t.Errorf("%s was refused with %d", c.Method, c.Status)
		}
	}
}

func TestCut(t *testing.T) {
	in := "start\n```\n" + strings.Repeat("code line\n", 400) + "```\nend"
	got := cut(in, 1000)
	if units(got) > 1000 || !strings.HasPrefix(got, "start\n```\ncode line\n") || !strings.HasSuffix(got, "code line\n```\nend") {
		t.Errorf("cut: %d characters, %.60q", units(got), got)
	}
	if !strings.Contains(got, "code line\n```\n… 3,") || !strings.Contains(got, " characters left out …\n```\ncode line\n") {
		t.Errorf("the fence is not closed and opened around the note:\n%s", got)
	}
	if openFence(got) != "" {
		t.Error("a fence is open at the end")
	}
}

// TestNothingLeavesTheQuote builds texts out of every sign that means something
// and checks what reaches the service.
func TestNothingLeavesTheQuote(t *testing.T) {
	r := newRig(t)
	r.hello()
	parts := []string{"**", "*", "`", "``", "```", "\n```\n", "\n~~~\n", "[", "](", ")", "![", "\\", "|", "\n|-|-|\n", "\n# ", "<b>", "</blockquote>",
		"<", ">", "&", "&lt;", "&#60;", " ", "\n", "word", "é", "👍", "\t", "\r\n", "\u202e", "__"}
	rnd := rand.New(rand.NewPCG(1, 2))
	for range 500 {
		var b strings.Builder
		for range 1 + rnd.IntN(24) {
			b.WriteString(parts[rnd.IntN(len(parts))])
		}
		q := b.String()
		html, shown := render(channel.Message{Title: "T", Quote: q, Foot: []string{"F"}}, form{limit: maxText})
		sent := r.send(channel.Message{Title: "T", Quote: q, Foot: []string{"F"}})
		if shown != sent.Text {
			t.Fatalf("%q: the service shows %q, this package says %q", q, sent.Text, shown)
		}
		if html != "<b>T</b>\nF" {
			in, ok := strings.CutPrefix(html, "<b>T</b>\n<blockquote>")
			in, ok2 := strings.CutSuffix(in, "</blockquote>\nF")
			if !ok || !ok2 || strings.Contains(in, "blockquote>") && !strings.Contains(in, "&lt;/blockquote&gt;") || strings.Contains(in, "<blockquote") || strings.Contains(in, "</blockquote") {
				t.Fatalf("%q became %s", q, html)
			}
		}
	}
	for _, c := range r.fake.Calls() {
		if c.Status != 200 {
			t.Fatalf("refused with %d: %s", c.Status, c.Body)
		}
	}
}

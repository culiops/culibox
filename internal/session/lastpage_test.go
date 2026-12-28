package session

import (
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/culiops/culibox/internal/config"
)

func TestLastPageOf(t *testing.T) {
	long := strings.Repeat("d/", 300) + "a.html"
	cases := []struct {
		name, text string
		written    []string
		want       string
	}{
		{"named, with a full stop", "See mockups/options.html.", nil, "mockups/options.html"},
		{"two names: the last", "Compare a.html with b.html", nil, "b.html"},
		{"an address is not a file", "Open http://localhost:5173/x.html", nil, ""},
		{"an address and a file", "a.html, or https://example.com/x.html", nil, "a.html"},
		{"a file address", "Open file:///home/u/p/a.html", nil, "/home/u/p/a.html"},
		{"markdown", "Done: [**the page**](docs/a.html) and `b/c.htm`", nil, "b/c.htm"},
		{"a place in it", "see a.html#two, a.html:12", nil, "a.html"},
		{"capitals", "see A.HTML", nil, "A.HTML"},
		{"none in the text", "Done.", []string{"a.html", "b.html"}, "b.html"},
		{"none at all", "Done.", nil, ""},
		// The page it wrote is the one to see, not the file it only speaks of.
		{"a written one wins over one spoken of", "options.html is ready, based on index.html", []string{"/w/options.html"}, "/w/options.html"},
		{"the last of the written ones named", "a.html and b.html, like c.html", []string{"/w/b.html", "/w/a.html"}, "/w/b.html"},
		{"another folder's file of that name is not it", "see docs/a.html", []string{"/w/src/a.html"}, "docs/a.html"},
		{"part of a name is not it", "see a.html", []string{"/w/data.html"}, "a.html"},
		{"a pattern", "all *.html files, <name>.html, .html", nil, ""},
		{"another kind", "a.html.bak and a.htmlx", nil, ""},
		{"too long", long, nil, ""},
		{"too long, written", "Done.", []string{"a.html", long}, "a.html"},
		{"a control character", "Done.", []string{"a\x1b[31m.html"}, ""},
		{"a letter that turns the line round", "see a\u202elmth.html", nil, ""},
	}
	for _, c := range cases {
		if got, _ := lastPageOf(c.text, c.written); got != c.want {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
	}
}

// The end of a transcript is the agent's to write: full of names and of writes, it
// must not hold List, which every session's row waits for.
func TestPeekPageStaysFast(t *testing.T) {
	names := strings.Repeat("a.htm ", 20000)
	written := make([]string, 0, 1500)
	for i := range 1500 {
		written = append(written, "/w/"+strings.Repeat("\u00e9/", 40)+strconv.Itoa(i)+".html")
	}
	start := time.Now()
	if p, _ := lastPageOf(names, written); p != "a.htm" {
		t.Errorf("page %q", p)
	}
	if d := time.Since(start); d > time.Second {
		t.Errorf("took %v", d)
	}
}

// A message may name a file that is not there: the written page goes along as the second choice.
func TestLastPageOfSpare(t *testing.T) {
	for _, c := range []struct {
		name, text        string
		written           []string
		want, wantWritten string
	}{
		{"named but not written", "Replaces old.html.", []string{"/w/a.html", "/w/b.html"}, "old.html", "/w/b.html"},
		{"named and written", "See b.html", []string{"/w/b.html", "/w/c.html"}, "/w/b.html", ""},
		{"only written", "Done.", []string{"/w/a.html"}, "/w/a.html", ""},
		{"only named", "See a.html", nil, "a.html", ""},
	} {
		if p, w := lastPageOf(c.text, c.written); p != c.want || w != c.wantWritten {
			t.Errorf("%s: %q, %q, want %q, %q", c.name, p, w, c.want, c.wantWritten)
		}
	}
}

const (
	pgAsk   = `{"type":"user","message":{"role":"user","content":"show me"}}` + "\n"
	pgWrite = `{"type":"assistant","message":{"role":"assistant","content":[{"type":"tool_use","id":"t1","name":"Write","input":{"file_path":"/w/a.html","content":"x"}}]}}` + "\n"
	pgOK    = `{"type":"user","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"t1","content":"ok"}]}}` + "\n"
	pgFail  = `{"type":"user","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"t1","is_error":true,"content":"no"}]}}` + "\n"
	pgSay   = `{"type":"assistant","message":{"role":"assistant","content":[{"type":"text","text":"Have a look."}]}}` + "\n"
	pgNamed = `{"type":"assistant","message":{"role":"assistant","content":[{"type":"text","text":"See old.html"}]}}` + "\n"
	pgMeta  = `{"type":"user","isMeta":true,"message":{"role":"user","content":[{"type":"text","text":"a skill"}]}}` + "\n"
	pgNote  = `{"type":"user","message":{"role":"user","content":"<task-notification>\n<task-id>1</task-id>"}}` + "\n"
	pgSum   = `{"type":"user","isCompactSummary":true,"message":{"role":"user","content":"This session is being continued"}}` + "\n"
	pgLocal = `{"type":"user","message":{"role":"user","content":"<command-name>/usage</command-name>"}}` + "\n"
)

func TestPeekPage(t *testing.T) {
	cases := []struct{ name, tail, want string }{
		{"written in this turn", pgAsk + pgWrite + pgOK + pgSay, "/w/a.html"},
		{"written in an earlier turn", pgAsk + pgWrite + pgOK + pgSay + pgAsk + pgSay, ""},
		{"the write failed", pgAsk + pgWrite + pgFail + pgSay, ""},
		{"the write has no answer", pgAsk + pgWrite + pgSay, ""},
		{"named in an earlier turn, nothing said since", pgAsk + pgNamed + pgAsk, ""},
		{"named", pgAsk + pgNamed, "old.html"},
		{"what the agent's program wrote as the person", pgAsk + pgWrite + pgOK + pgMeta + pgNote + pgSum + pgLocal + pgSay, "/w/a.html"},
		{"still in a call", pgAsk + pgWrite, ""},
		{"the start is cut off", `e":"x"}}` + "\n" + pgWrite + pgOK + pgSay, "/w/a.html"},
	}
	for _, c := range cases {
		p, ok := parsePeekTail([]byte(c.tail))
		if !ok || p.page != c.want {
			t.Errorf("%s: page %q (ok %v), want %q", c.name, p.page, ok, c.want)
		}
	}
}

func TestListPage(t *testing.T) {
	done := pgAsk + pgWrite + pgOK + pgSay
	info := func(tail string, change func(s *Session)) Info {
		t.Helper()
		m, _ := newPeekTestManager(t, "/w", tail)
		s := m.sessions["s1"]
		s.Runtime = config.RuntimeBox
		if change != nil {
			change(s)
		}
		return m.List()[0]
	}
	if got := info(done, nil); got.Need != "turn" || got.Page != "/w/a.html" {
		t.Fatalf("a finished turn in a box: need %q page %q, want turn and /w/a.html", got.Need, got.Page)
	}
	if got := info(pgAsk+pgWrite+pgOK+pgNamed, nil); got.Page != "old.html" || got.PageWritten != "/w/a.html" {
		t.Errorf("named one, wrote another: page %q written %q", got.Page, got.PageWritten)
	}
	if got := info(pgAsk+pgWrite+pgOK+pgNamed, func(s *Session) { s.Runtime = config.RuntimeHost }); got.Page != "" || got.PageWritten != "" {
		t.Errorf("a Host session: page %q written %q", got.Page, got.PageWritten)
	}
	if got := info(done, func(s *Session) { s.lastActivityAt = time.Now() }); got.Need == "turn" || got.Page != "" {
		t.Errorf("a working session: need %q page %q", got.Need, got.Page)
	}
	if got := info(pgAsk+pgNamed+pgWrite, nil); got.Need != "ask" || got.Page != "" {
		t.Errorf("a session that asks: need %q page %q", got.Need, got.Page)
	}
}

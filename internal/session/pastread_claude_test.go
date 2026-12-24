package session

import (
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
	"unicode"
	"unicode/utf8"
)

const pastID = "aaaa1111-2222-3333-4444-555566667777"

// pastLine is one hand-written transcript record of conversation pastID; kv
// overrides or adds fields.
func pastLine(typ string, kv map[string]any) string {
	m := map[string]any{"type": typ, "sessionId": pastID, "timestamp": "2026-03-01T10:00:00Z"}
	for k, v := range kv {
		m[k] = v
	}
	b, _ := json.Marshal(m)
	return string(b) + "\n"
}

func pastUser(content any, kv map[string]any) string {
	m := map[string]any{"message": map[string]any{"role": "user", "content": content}}
	for k, v := range kv {
		m[k] = v
	}
	return pastLine("user", m)
}

func pastTitle(s string) string { return pastLine("ai-title", map[string]any{"aiTitle": s}) }

func pastAsst(model string, kv map[string]any) string {
	m := map[string]any{"message": map[string]any{"role": "assistant", "model": model, "content": []any{}}}
	for k, v := range kv {
		m[k] = v
	}
	return pastLine("assistant", m)
}

// pastDir writes body as <slug>/<id>.jsonl under a fresh root.
func pastDir(t *testing.T, body string) (*os.Root, string) {
	t.Helper()
	dir := t.TempDir()
	rel := "-work-proj/" + pastID + ".jsonl"
	if err := os.MkdirAll(filepath.Join(dir, "-work-proj"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, rel), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return openPastRoot(t, dir), rel
}

func openPastRoot(t *testing.T, dir string) *os.Root {
	t.Helper()
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { root.Close() })
	return root
}

func readPastOK(t *testing.T, body string, box bool) pastText {
	t.Helper()
	root, rel := pastDir(t, body)
	pt, err := readPast(root, rel, pastID, box)
	if err != nil {
		t.Fatal(err)
	}
	return pt
}

func TestReadPast(t *testing.T) {
	body := pastLine("mode", nil) +
		pastUser("<command-name>/clear</command-name>", nil) +
		pastUser("<local-command-stdout>x</local-command-stdout>", nil) +
		pastUser("meta text", map[string]any{"isMeta": true}) +
		pastUser("side text", map[string]any{"isSidechain": true}) +
		pastUser("summary text", map[string]any{"isCompactSummary": true}) +
		pastUser([]any{map[string]any{"type": "tool_result", "content": "result"}}, nil) +
		pastUser([]any{map[string]any{"type": "text", "text": "\n  fix the login page\nand the footer"}},
			map[string]any{"timestamp": "2026-03-01T09:00:00Z", "cwd": "/work/proj", "gitBranch": "main"}) +
		pastUser("a later message", nil) +
		pastTitle("Old title") +
		pastAsst("model-a", map[string]any{"gitBranch": "main"}) +
		pastTitle("New title") +
		pastAsst("model-b", map[string]any{"gitBranch": "feat/x", "cwd": "/work/proj/sub", "timestamp": "2026-03-02T11:00:00Z"}) +
		pastAsst("model-side", map[string]any{"isSidechain": true}) +
		pastAsst("<synthetic>", nil)
	pt := readPastOK(t, body, false)
	want := pastText{
		Title: "New title", First: "fix the login page", Head: "fix the login page\nand the footer", FirstFull: "fix the login page\nand the footer",
		Branch: "feat/x", Model: "model-b", Cwd: "/work/proj",
		Started: time.Date(2026, 3, 1, 10, 0, 0, 0, time.UTC), Last: time.Date(2026, 3, 2, 11, 0, 0, 0, time.UTC),
	}
	if !pt.Started.Equal(want.Started) || !pt.Last.Equal(want.Last) {
		t.Errorf("times = %v %v, want %v %v", pt.Started, pt.Last, want.Started, want.Last)
	}
	pt.Started, pt.Last, want.Started, want.Last = time.Time{}, time.Time{}, time.Time{}, time.Time{}
	if pt != want {
		t.Errorf("got %+v\nwant %+v", pt, want)
	}
}

func TestReadPastHostileText(t *testing.T) {
	key := "AKIA" + strings.Repeat("Q", 16)
	bad := "<img src=x onerror=alert(1)> \x1b[31mred\x1b[0m \u202egnp.exe \u200f\u009b " + key
	body := pastUser(bad+"\nsecond\x07 line "+key, map[string]any{"gitBranch": bad}) +
		pastTitle(bad+"\nnext") + pastAsst(bad, map[string]any{"gitBranch": bad})
	pt := readPastOK(t, body, false)
	for name, s := range map[string]string{"title": pt.Title, "first": pt.First, "full": pt.FirstFull, "branch": pt.Branch, "model": pt.Model} {
		if s == "" {
			t.Errorf("%s is empty", name)
		}
		if strings.Contains(s, key) || !strings.Contains(s, "[masked:aws-key-id]") {
			t.Errorf("%s not masked: %q", name, s)
		}
		for _, r := range s {
			if (unicode.IsControl(r) && !(name == "full" && r == '\n')) || unicode.Is(unicode.Cf, r) {
				t.Errorf("%s keeps %U: %q", name, r, s)
			}
		}
	}
	// Markup is text: the page shows it with textContent.
	if !strings.HasPrefix(pt.Title, "<img src=x onerror=alert(1)>") {
		t.Errorf("title = %q", pt.Title)
	}
}

func TestReadPastCaps(t *testing.T) {
	long := strings.Repeat("é ", 100<<10)
	pt := readPastOK(t, pastUser(long, nil)+pastTitle(long)+pastAsst(long, map[string]any{"gitBranch": long}), false)
	for name, s := range map[string]string{"title": pt.Title, "first": pt.First, "branch": pt.Branch, "model": pt.Model} {
		if n := utf8.RuneCountInString(s); n != pastLineMax || !utf8.ValidString(s) {
			t.Errorf("%s: %d runes", name, n)
		}
	}
	if len(pt.FirstFull) > pastFullMax || len(pt.FirstFull) < pastFullMax-8 || !utf8.ValidString(pt.FirstFull) {
		t.Errorf("FirstFull: %d bytes", len(pt.FirstFull))
	}
}

type countReaderAt struct {
	r io.ReaderAt
	n int
}

func (c *countReaderAt) ReadAt(p []byte, off int64) (int, error) {
	n, err := c.r.ReadAt(p, off)
	c.n += n
	return n, err
}

func TestReadPastHugeFirstLine(t *testing.T) {
	body := pastUser(strings.Repeat("x", 3<<20), map[string]any{"gitBranch": "head-branch"}) +
		pastUser("second message", nil) + pastTitle("From the tail") + pastAsst("m", map[string]any{"gitBranch": "b"})
	c := &countReaderAt{r: strings.NewReader(body)}
	pt, err := readPastFrom(c, int64(len(body)), pastID, false)
	if err != nil {
		t.Fatal(err)
	}
	if pt.First != "" || pt.FirstFull != "" || pt.Title != "From the tail" || pt.Branch != "b" || pt.Model != "m" {
		t.Errorf("got %+v", pt)
	}
	if c.n > pastHeadMax+pastTailMax {
		t.Errorf("read %d bytes", c.n)
	}
}

// A large file: the first message and the folder are the head's, the title
// falls back to the head, branch and model come from the tail only.
func TestReadPastHeadAndTail(t *testing.T) {
	var sb strings.Builder
	sb.WriteString(pastUser("first words", map[string]any{"cwd": "/work/proj", "gitBranch": "head-branch"}) + pastTitle("Head title"))
	filler := pastLine("x", map[string]any{"pad": strings.Repeat("p", 1000)})
	for sb.Len() < pastHeadMax+pastTailMax {
		sb.WriteString(filler)
	}
	sb.WriteString(pastAsst("tail-model", nil))
	pt := readPastOK(t, sb.String(), false)
	if pt.Title != "Head title" || pt.First != "first words" || pt.Cwd != "/work/proj" || pt.Model != "tail-model" || pt.Branch != "" {
		t.Errorf("got %+v", pt)
	}
}

func TestReadPastNotThisConversation(t *testing.T) {
	other := map[string]any{"sessionId": "bbbb"}
	for name, body := range map[string]string{
		"empty":    "",
		"other id": pastUser("hello", other) + pastLine("ai-title", map[string]any{"aiTitle": "t", "sessionId": "bbbb"}),
		"no id":    `{"type":"user","message":{"role":"user","content":"hello"}}` + "\n",
		"junk":     "not json\n\x00\x00\n[]\n",
	} {
		root, rel := pastDir(t, body)
		if pt, err := readPast(root, rel, pastID, false); !errors.Is(err, errNotThisConversation) || pt != (pastText{}) {
			t.Errorf("%s: %+v, %v", name, pt, err)
		}
	}
	// Records of another conversation are not used beside matching ones.
	pt := readPastOK(t, pastUser("theirs", other)+pastUser("mine", nil)+
		pastLine("ai-title", map[string]any{"aiTitle": "theirs", "sessionId": "bbbb"}), false)
	if pt.First != "mine" || pt.Title != "" {
		t.Errorf("got %+v", pt)
	}
}

func TestReadPastCutLastLine(t *testing.T) {
	cut := pastTitle("cut off")
	pt := readPastOK(t, pastTitle("whole")+pastUser("hi", nil)+cut[:len(cut)-10], false)
	if pt.Title != "whole" || pt.First != "hi" {
		t.Errorf("got %+v", pt)
	}
}

func TestReadPastFutureTimeClamped(t *testing.T) {
	future := map[string]any{"timestamp": "2099-01-01T00:00:00Z"}
	pt := readPastOK(t, pastUser("hi", future)+pastAsst("m", future), false)
	now := time.Now()
	if pt.Started.After(now) || pt.Last.After(now) || pt.Started.IsZero() || pt.Last.IsZero() {
		t.Errorf("Started %v Last %v", pt.Started, pt.Last)
	}
}

// A folder is only taken from a Host file, and only when it is a clean absolute
// path that needs no cleaning or masking to be shown.
func TestReadPastCwd(t *testing.T) {
	for _, tc := range []struct {
		cwd  string
		box  bool
		want string
	}{
		{"/work/proj", false, "/work/proj"},
		{"/work/proj", true, ""},
		{"work/proj", false, ""},
		{"/work/../etc", false, ""},
		{"/work/a\x1bb", false, ""},
		{"/work/a\u202eb", false, ""},
		{"/work/AKIA" + strings.Repeat("Q", 16), false, ""},
		{"/" + strings.Repeat("a", 5000), false, ""},
	} {
		if got := readPastOK(t, pastUser("hi", map[string]any{"cwd": tc.cwd}), tc.box).Cwd; got != tc.want {
			t.Errorf("cwd %q box=%v: got %q", tc.cwd, tc.box, got)
		}
	}
}

func TestReadPastRefusesLinksAndFIFO(t *testing.T) {
	dir := t.TempDir()
	name := pastID + ".jsonl"
	real := filepath.Join(dir, "real")
	for _, d := range []string{real, filepath.Join(dir, "filelink"), filepath.Join(dir, "fifo")} {
		if err := os.Mkdir(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(real, name), []byte(pastUser("hi", nil)), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("../real/"+name, filepath.Join(dir, "filelink", name)); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("real", filepath.Join(dir, "dirlink")); err != nil {
		t.Fatal(err)
	}
	mkFifo(t, filepath.Join(dir, "fifo", name), time.Now())
	root := openPastRoot(t, dir)
	for _, d := range []string{"filelink", "dirlink", "fifo"} {
		within2s(t, d, func() {
			pt, err := readPast(root, d+"/"+name, pastID, false)
			if err == nil || errors.Is(err, errNotThisConversation) || errors.Is(err, fs.ErrNotExist) || pt != (pastText{}) {
				t.Errorf("%s: %+v, %v", d, pt, err)
			}
		})
	}
	if _, err := readPast(root, "real/gone.jsonl", pastID, false); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("missing file: %v", err)
	}
}

func TestReadPastReadError(t *testing.T) {
	_, err := readPastFrom(failReaderAt{}, 100, pastID, false)
	if !errors.Is(err, io.ErrClosedPipe) {
		t.Errorf("err = %v", err)
	}
}

type failReaderAt struct{}

func (failReaderAt) ReadAt([]byte, int64) (int, error) { return 0, io.ErrClosedPipe }

// fakeKey is shaped like an AWS key id; built here so no scanner sees one.
func fakeKey() string { return "AKIA" + strings.Repeat("Q", 16) }

// What is returned must not keep the line it was cut from alive.
func TestReadPastKeepsNoLargeBuffers(t *testing.T) {
	body := pastUser("hi\n"+strings.Repeat("word ", 13000), map[string]any{"cwd": "/work/proj"}) +
		pastTitle("t"+strings.Repeat(" ", 8000)) +
		pastAsst("m"+strings.Repeat(" ", 8000), map[string]any{"gitBranch": "b" + strings.Repeat(" ", 8000)})
	heap := func() int64 {
		runtime.GC()
		runtime.GC()
		var ms runtime.MemStats
		runtime.ReadMemStats(&ms)
		return int64(ms.HeapAlloc)
	}
	before := heap()
	kept := make([]pastText, 400)
	for i := range kept {
		pt, err := readPastFrom(strings.NewReader(body), int64(len(body)), pastID, false)
		if err != nil {
			t.Fatal(err)
		}
		pt.FirstFull = ""
		kept[i] = pt
	}
	if grew := heap() - before; grew > 4<<20 {
		t.Errorf("400 small results keep %d bytes", grew)
	}
	runtime.KeepAlive(kept)
}

// A long raw text is cut before it is cleaned, back to a whole word, so no part
// of a key is left at the cut.
func TestReadPastCutNeverShowsHalfAKey(t *testing.T) {
	key := fakeKey()
	at := func(n int) string { return "x" + strings.Repeat(" ", n-1-10) + key + " after" }
	full := "x " + strings.Repeat("\ufe0f", (pastFullMax+8<<10)/3-6) + " " + key + " after"
	words := strings.Repeat("ab ", 63) + " " + key
	fullWords := strings.Repeat("abc ", (pastFullMax-8)/4) + key
	for name, body := range map[string]string{
		"title at the raw cut":  pastTitle(at(8<<10)) + pastUser("hi", nil),
		"full at the raw cut":   pastUser(full, nil),
		"title at 200 runes":    pastTitle(words),
		"first at 200 runes":    pastUser(words, nil),
		"full at 64 KiB":        pastUser(fullWords, nil),
		"one endless raw title": pastTitle(strings.Repeat("y", 8<<10-10)+key) + pastUser("hi", nil),
	} {
		pt := readPastOK(t, body, false)
		for _, s := range []string{pt.Title, pt.First, pt.FirstFull} {
			if strings.Contains(s, "AKIA") {
				t.Errorf("%s: part of a key is shown: ...%q", name, s[max(0, len(s)-40):])
			}
		}
	}
	if pt := readPastOK(t, pastTitle(strings.Repeat("y", 9<<10))+pastUser("hi", nil), false); pt.Title != "" {
		t.Errorf("an endless word is kept: %d bytes", len(pt.Title))
	}
}

// Line ends, escape sequences and blank characters are dealt with before the
// mask, so none of them hides a key from it.
func TestReadPastNothingHidesAKey(t *testing.T) {
	key := fakeKey()
	secret := strings.Repeat("s", 40)
	for name, in := range map[string]string{
		"lone CR":        "foo\r" + key,
		"CRLF":           "foo\r\n" + key,
		"colour before":  "\x1b[31m" + key,
		"colour inside":  "AKIA\x1b[0;1m" + key[4:],
		"C1 CSI":         "\u009b31m" + key,
		"OSC":            "\x1b]0;title\x07" + key,
		"OSC with ST":    "\x1b]8;;http://x\x1b\\" + key,
		"variation":      "AKIA\ufe0f" + key[4:],
		"supplement":     "AKIA\U000e0101" + key[4:],
		"joiner":         "AKIA\u034f" + key[4:],
		"braille blank":  "AKIA\u2800" + key[4:],
		"hangul filler":  "AKIA\u3164" + key[4:],
		"control spaced": "aws_secret_access_key\x01=\x01" + secret,
	} {
		pt := readPastOK(t, pastUser(in, nil)+pastTitle(in), false)
		for _, s := range []string{pt.Title, pt.First, pt.FirstFull} {
			if strings.Contains(s, key[4:]) || strings.Contains(s, secret) {
				t.Errorf("%s: %q", name, s)
			}
		}
		// First is one line, so it may end before the key.
		if !strings.Contains(pt.Title, "[masked:") || !strings.Contains(pt.FirstFull, "[masked:") {
			t.Errorf("%s: %q %q", name, pt.Title, pt.FirstFull)
		}
	}
}

func TestReadPastLineSeparators(t *testing.T) {
	pt := readPastOK(t, pastUser("one\u2028two\u2029three\r\nfour\rfive", nil)+pastTitle("a\u2028b\u2029c"), false)
	if pt.Title != "a b c" || pt.First != "one two three" || pt.FirstFull != "one two three\nfour\nfive" {
		t.Errorf("got %+v", pt)
	}
}

func TestReadPastInvisibleIsEmpty(t *testing.T) {
	blank := " \u2800\u3164\u034f\ufe0f\u200b\x1b[0m "
	pt := readPastOK(t, pastUser(blank, nil)+pastUser("real", nil)+pastTitle(blank), false)
	if pt.Title != "" || pt.First != "real" || pt.FirstFull != "real" {
		t.Errorf("got %+v", pt)
	}
}

func TestReadPastSkipsPlumbing(t *testing.T) {
	var sb strings.Builder
	for _, s := range []string{
		"<bash-input>ls</bash-input>", "<bash-stdout>x</bash-stdout>", "<bash-stderr>x</bash-stderr>",
		"<ide_opened_file>f</ide_opened_file>", "<ide_selection>s</ide_selection>",
		"[Request interrupted by user]", "[Request interrupted by user for tool use]",
		"<command-name>/clear</command-name>\n<command-args></command-args>",
	} {
		sb.WriteString(pastUser(s, nil))
	}
	sb.WriteString(pastUser([]any{map[string]any{"type": "image", "source": map[string]any{}}}, nil))
	sb.WriteString(pastUser([]any{
		map[string]any{"type": "text", "text": "<ide_opened_file>f</ide_opened_file>"},
		map[string]any{"type": "text", "text": "the question"},
	}, nil))
	if pt := readPastOK(t, sb.String(), false); pt.First != "the question" || pt.FirstFull != "the question" {
		t.Errorf("got %+v", pt)
	}
}

func TestReadPastSlashCommandWords(t *testing.T) {
	cmd := "<command-message>review</command-message>\n<command-name>/review</command-name>\n<command-args>the login page</command-args>"
	if pt := readPastOK(t, pastUser(cmd, nil)+pastUser("later", nil), false); pt.First != "the login page" {
		t.Errorf("First = %q", pt.First)
	}
}

func TestReadPastTitles(t *testing.T) {
	custom := func(s string) string { return pastLine("custom-title", map[string]any{"customTitle": s}) }
	other := pastLine("custom-title", map[string]any{"customTitle": "theirs", "sessionId": "bbbb"})
	for name, tc := range map[string]struct{ body, want string }{
		"renamed":             {custom("mine") + pastTitle("ai") + other, "mine"},
		"last rename":         {custom("one") + custom("two"), "two"},
		"blank does not wipe": {pastTitle("good") + pastTitle(" \u200b "), "good"},
		"blank rename":        {custom("mine") + custom("  ") + pastTitle("ai"), "mine"},
	} {
		if got := readPastOK(t, tc.body, false).Title; got != tc.want {
			t.Errorf("%s: %q, want %q", name, got, tc.want)
		}
	}
	// Head and tail of a large file: the tail wins, a rename in the head still
	// beats a later ai-title.
	filler := strings.Repeat(pastLine("x", map[string]any{"pad": strings.Repeat("p", 1000)}), 1400)
	if got := readPastOK(t, pastTitle("head")+filler+pastTitle("tail"), false).Title; got != "tail" {
		t.Errorf("titles in both: %q", got)
	}
	if got := readPastOK(t, custom("mine")+filler+pastTitle("tail"), false).Title; got != "mine" {
		t.Errorf("rename in the head: %q", got)
	}
}

func TestReadPastRecordTypes(t *testing.T) {
	msg := map[string]any{"role": "user", "model": "wrong", "content": "wrong"}
	pt := readPastOK(t, pastLine("other", map[string]any{"message": msg, "aiTitle": "wrong", "customTitle": "wrong"})+
		pastLine("ai-title", map[string]any{"customTitle": "wrong"})+
		pastLine("custom-title", map[string]any{"aiTitle": "wrong"})+
		pastLine("assistant", map[string]any{"message": msg})+
		pastUser("right", map[string]any{"message": map[string]any{"role": "user", "model": "no", "content": "right"}}), false)
	if pt.Title != "" || pt.First != "right" || pt.Model != "wrong" {
		t.Errorf("got %+v", pt)
	}
}

func TestReadPastLimits(t *testing.T) {
	body := pastTitle("t") + strings.Repeat(pastLine("x", nil), 30000)
	c := &countReaderAt{r: strings.NewReader(body)}
	if _, err := readPastFrom(c, int64(len(body)), pastID, false); err != nil || len(body) <= 1310720 || c.n != 1310720 {
		t.Errorf("read %d of %d bytes, %v", c.n, len(body), err)
	}
	// The last record is larger than the tail: nothing is known from it.
	pt := readPastOK(t, pastUser("hi", nil)+filler1MiB()+pastAsst("m", map[string]any{"pad": strings.Repeat("p", 300<<10)}), false)
	if pt.First != "hi" || !pt.Last.IsZero() || pt.Model != "" {
		t.Errorf("got %+v", pt)
	}
}

func filler1MiB() string {
	return strings.Repeat(pastLine("x", map[string]any{"pad": strings.Repeat("p", 1000)}), 1100)
}

// The size was read before the file shrank.
func TestReadPastShrunkFile(t *testing.T) {
	body := pastUser("hi", nil) + pastTitle("t")
	for _, size := range []int{len(body) + 100, 3 << 20} {
		pt, err := readPastFrom(strings.NewReader(body), int64(size), pastID, false)
		if err != nil || pt.First != "hi" || pt.Title != "t" {
			t.Errorf("size %d: %+v, %v", size, pt, err)
		}
	}
}

func TestReadPastEmptyID(t *testing.T) {
	body := `{"type":"ai-title","aiTitle":"t"}` + "\n"
	if _, err := readPastFrom(strings.NewReader(body), int64(len(body)), "", false); !errors.Is(err, errNotThisConversation) {
		t.Errorf("err = %v", err)
	}
}

// A folder that is a link is refused, whether or not its target is there.
func TestReadPastLinkedFolderGoneIsNotMissing(t *testing.T) {
	dir := t.TempDir()
	if err := os.Symlink("nowhere", filepath.Join(dir, "link")); err != nil {
		t.Fatal(err)
	}
	_, err := readPast(openPastRoot(t, dir), "link/"+pastID+".jsonl", pastID, false)
	if err == nil || errors.Is(err, fs.ErrNotExist) {
		t.Errorf("err = %v", err)
	}
}

// Removing an escape sequence must not take the first letter of the key behind
// it: the rest would not be masked.
func TestReadPastEscapeNeverEatsAKey(t *testing.T) {
	gh := "gh" + "p_" + strings.Repeat("q", 36)
	ant := "sk-" + "ant-" + strings.Repeat("q", 24)
	for _, key := range []string{fakeKey(), "ASIA" + strings.Repeat("Q", 16), gh, ant} {
		for _, esc := range []string{"\x1b", "\x1b[", "\x1b[1;", "\u009b", "\x1b(", "\x1b ", "\u009b "} {
			pt := readPastOK(t, pastUser("a "+esc+key, nil)+pastTitle("a "+esc+key), false)
			for _, s := range []string{pt.Title, pt.First, pt.FirstFull} {
				if strings.Contains(s, key[1:]) {
					t.Errorf("%q before %s: %q", esc, key[:4], s)
				}
			}
		}
	}
}

// A folder that is no git repository has no branch, whatever Claude Code writes,
// and a folder that stopped being on one has none either.
func TestReadPastNoBranch(t *testing.T) {
	head := map[string]any{"gitBranch": "HEAD"}
	for name, body := range map[string]string{
		"never":     pastUser("hi", head) + pastAsst("m", head),
		"not later": pastUser("hi", map[string]any{"gitBranch": "main"}) + pastAsst("m", head),
	} {
		if b := readPastOK(t, body, false).Branch; b != "" {
			t.Errorf("%s: branch %q", name, b)
		}
	}
	if b := readPastOK(t, pastUser("hi", head)+pastAsst("m", map[string]any{"gitBranch": "HEAD-fix"}), false).Branch; b != "HEAD-fix" {
		t.Errorf("branch %q", b)
	}
}

// What a search looks in: the beginning of the first message, all its lines.
func TestReadPastSearchText(t *testing.T) {
	key := "AKIA" + strings.Repeat("Q", 16)
	pt := readPastOK(t, pastUser("Subject\n\nplease look at the footer "+key+"\n"+strings.Repeat("é ", 5000)+"the end", nil), false)
	if !strings.HasPrefix(pt.Head, "Subject\n\nplease look at the footer [masked:aws-key-id]") || strings.Contains(pt.Head, "the end") ||
		len(pt.Head) > pastHeadTextMax || len(pt.Head) < pastHeadTextMax-2 || !utf8.ValidString(pt.Head) {
		t.Errorf("%d bytes: %.80q", len(pt.Head), pt.Head)
	}
}

// Only the records that can still say something are decoded: a list has
// thousands of files.
func TestReadPastDecodesLittle(t *testing.T) {
	var sb strings.Builder
	sb.WriteString(pastUser("first words", map[string]any{"cwd": "/work/proj"}))
	for sb.Len() < 800<<10 {
		sb.WriteString(pastAsst("model", map[string]any{"gitBranch": "main", "pad": strings.Repeat("p", 1000)}))
	}
	sb.WriteString(pastTitle("Late title") + pastAsst("last-model", map[string]any{"gitBranch": "main"}))
	p := pastParse{id: pastID, now: time.Now()}
	p.scan([]byte(sb.String()), true, true)
	if p.decoded > 5 || p.first != "first words" || p.title != "Late title" || p.model != "last-model" || p.branch != "main" {
		t.Errorf("decoded %d records: %+v", p.decoded, p)
	}
}

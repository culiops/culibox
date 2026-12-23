package session

import (
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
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
		Title: "New title", First: "fix the login page", FirstFull: "fix the login page\nand the footer",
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
	long := strings.Repeat("é", 100<<10)
	pt := readPastOK(t, pastUser(long, nil)+pastTitle(long)+pastAsst(long, map[string]any{"gitBranch": long}), false)
	for name, s := range map[string]string{"title": pt.Title, "first": pt.First, "branch": pt.Branch, "model": pt.Model} {
		if n := utf8.RuneCountInString(s); n != pastLineMax || !utf8.ValidString(s) {
			t.Errorf("%s: %d runes", name, n)
		}
	}
	if len(pt.FirstFull) > pastFullMax || len(pt.FirstFull) < pastFullMax-4 || !utf8.ValidString(pt.FirstFull) {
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

package session

import (
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/culiops/culibox/internal/launcher"
)

// devnullSession is a Session whose PTY is /dev/null: Write succeeds and goes
// nowhere, which is all the submitted-flag logic needs.
func devnullSession(t *testing.T) *Session {
	t.Helper()
	f, err := os.OpenFile(os.DevNull, os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = f.Close() })
	return &Session{ID: "s1", ptmx: f}
}

func submittedOf(s *Session) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.submitted
}

// Only Enter counts. xterm sends focus reports and CPR/DA replies on its own, so
// "any byte" would mark a never-prompted agent as prompted the moment you click
// into its pane.
func TestWriteMarksSubmittedOnlyOnEnter(t *testing.T) {
	for _, in := range []string{"\x1b[I", "\x1b[O", "\x1b[12;5R", "\x1b[?1;2c", "hello", "\n"} {
		s := devnullSession(t)
		if _, err := s.Write([]byte(in)); err != nil {
			t.Fatal(err)
		}
		if submittedOf(s) {
			t.Errorf("Write(%q) marked the session submitted; only Enter (\\r) may", in)
		}
	}
	s := devnullSession(t)
	calls := 0
	s.onSubmitted = func() { calls++ }
	if _, err := s.Write([]byte("fix the bug\r")); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Write([]byte("\r")); err != nil {
		t.Fatal(err)
	}
	if !submittedOf(s) {
		t.Fatal("Enter did not mark the session submitted")
	}
	if calls != 1 {
		t.Errorf("onSubmitted called %d times, want 1 (false->true edge only)", calls)
	}
}

// A bracketed paste carries its line breaks as \r, and the program puts them in its input: nothing was sent. Counting them
// made an agent that was never given a turn read "waiting", with a warning that it asks something.
func TestWritePastedLineBreaksAreNotEnter(t *testing.T) {
	const on, off = "\x1b[200~", "\x1b[201~"
	for in, want := range map[string]bool{
		on + "one\rtwo" + off:                        false,
		on + "one\rtwo" + off + on + "three\r" + off: false,
		on + "one\rtwo":                              false, // the end comes with the next write
		on + "one\rtwo" + off + "\r":                 true,  // SendMessage's shape: a paste, then Enter
		"\r" + on + "one" + off:                      true,
		off + "\r":                                   true, // an end with no start is no paste
	} {
		s := devnullSession(t)
		if _, err := s.Write([]byte(in)); err != nil {
			t.Fatal(err)
		}
		if got := submittedOf(s); got != want {
			t.Errorf("Write(%q): submitted=%v, want %v", in, got, want)
		}
		if muted := !s.inputMuteUntil.IsZero(); muted == want {
			t.Errorf("Write(%q): muted=%v; the echo of a paste is the viewer's doing, a submitted line's is not", in, muted)
		}
	}
}

// The page sends a long paste in pieces, cut anywhere, also inside a marker: the line breaks of the later ones are the paste's too,
// and the first Enter after it is one.
func TestWriteAPasteInPieces(t *testing.T) {
	const paste = "\x1b[200~one\rtwo\rthree\x1b[201~"
	write := func(s *Session, in string) {
		if _, err := s.Write([]byte(in)); err != nil {
			t.Fatal(err)
		}
	}
	for i := 1; i < len(paste); i++ {
		for j := i; j < len(paste); j++ {
			if string(paste[i:j]) == "\r" {
				continue // a lone \r is the Enter key; the page's pieces are 16 KiB
			}
			s := devnullSession(t)
			write(s, paste[:i])
			if i < j {
				write(s, paste[i:j])
			}
			write(s, paste[j:])
			if submittedOf(s) {
				t.Fatalf("pieces %q %q %q marked the session submitted", paste[:i], paste[i:j], paste[j:])
			}
			write(s, "go\r")
			if !submittedOf(s) {
				t.Fatalf("pieces %q %q %q: the line after the paste is no Enter", paste[:i], paste[i:j], paste[j:])
			}
		}
	}
	// A long one, and the state is the session's own.
	s, other := devnullSession(t), devnullSession(t)
	write(s, "\x1b[200~"+strings.Repeat("line\r", 3000))
	write(other, "ls\r")
	write(s, strings.Repeat("line\r", 3000))
	write(s, "\x1b[I")
	write(s, "end\r\x1b[201~")
	if submittedOf(s) || !submittedOf(other) {
		t.Fatalf("submitted: the paste %v, the other session %v", submittedOf(s), submittedOf(other))
	}
}

// An end marker that never comes hides no Enter for long.
func TestWriteAPasteWithoutAnEndIsBounded(t *testing.T) {
	const open = "\x1b[200~one\r"
	s := devnullSession(t)
	for _, in := range []string{open, "\r"} { // the Enter key
		if _, err := s.Write([]byte(in)); err != nil {
			t.Fatal(err)
		}
	}
	if !submittedOf(s) {
		t.Error("the Enter key is no Enter")
	}
	for _, in := range []string{open, "\x1b[20"} { // inside a paste, and inside a marker
		s = devnullSession(t)
		t0 := time.Now()
		if cr, _ := s.paste.lineBreaks(t0, []byte(in)); cr {
			t.Fatalf("%q: an Enter", in)
		}
		if cr, _ := s.paste.lineBreaks(t0.Add(pasteGap), []byte("0~two\r")); cr {
			t.Errorf("%q: a piece that comes in time is not taken for the paste's", in)
		}
		s.paste = pasteInput{}
		s.paste.lineBreaks(t0, []byte(in))
		if cr, _ := s.paste.lineBreaks(t0.Add(pasteGap+time.Millisecond), []byte("0~two\r")); !cr {
			t.Errorf("%q: still a paste after a pause of more than %v", in, pasteGap)
		}
	}
}

// The pause is counted from the end of a write: a program that reads a long paste slowly holds the writer, not the page.
func TestWritePasteGapStartsWhenTheWriteEnds(t *testing.T) {
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	defer w.Close()
	s := &Session{ID: "s1", ptmx: w}
	read := make(chan time.Time, 1)
	go func() {
		time.Sleep(200 * time.Millisecond)
		read <- time.Now()
		_, _ = io.Copy(io.Discard, r)
	}()
	if _, err := s.Write([]byte("\x1b[200~" + strings.Repeat("x", 1<<20))); err != nil {
		t.Fatal(err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.paste.last.Before(<-read) {
		t.Error("the pause runs while the program still reads the paste")
	}
}

// It runs on every write: a key, and the largest piece the page sends.
func BenchmarkLineBreaks(b *testing.B) {
	for name, p := range map[string][]byte{"key": []byte("x"), "16KiB": []byte(strings.Repeat("a line of text\r", 1100))} {
		b.Run(name, func(b *testing.B) {
			t, now := pasteInput{in: name != "key"}, time.Now()
			t.last = now
			b.ReportAllocs()
			for b.Loop() {
				t.lineBreaks(now, p)
			}
		})
	}
}

func TestSessionMetaWithoutSubmittedDecodesNil(t *testing.T) {
	var md sessionMeta
	old := `{"agent":"claude","cwd":"/tmp/proj","created":"2026-08-01T00:00:00Z","runtime":"host"}`
	if err := json.Unmarshal([]byte(old), &md); err != nil {
		t.Fatal(err)
	}
	if md.Submitted != nil {
		t.Fatalf("Submitted=%v from a pre-feature record, want nil (unknown)", *md.Submitted)
	}
}

func TestSidecarSubmittedRoundTrip(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sessions.json")
	sc, err := openSidecar(path)
	if err != nil {
		t.Fatal(err)
	}
	sc.put("claude-1", sessionMeta{Agent: "claude", Submitted: boolPtr(false)})
	sc.setSubmitted("claude-1")
	sc.setSubmitted("nope") // absent id: no-op, never resurrects an entry
	re, err := openSidecar(path)
	if err != nil {
		t.Fatal(err)
	}
	md := re.all()["claude-1"]
	if md.Submitted == nil || !*md.Submitted {
		t.Fatalf("Submitted=%v after setSubmitted, want true persisted", md.Submitted)
	}
	if _, ok := re.all()["nope"]; ok {
		t.Fatal("setSubmitted created an entry for an unknown id")
	}
}

func TestReconcileRestoresSubmitted(t *testing.T) {
	cases := []struct {
		name string
		md   *bool
		want bool
	}{
		// A stale amber once beats hiding a waiting agent.
		{"pre-feature entry restores as submitted", nil, true},
		{"explicit false stays false", boolPtr(false), false},
		{"explicit true stays true", boolPtr(true), true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			fb := newFakeBackend()
			fb.seedLive("claude-2")
			path := writeSidecar(t, t.TempDir(), map[string]sessionMeta{
				"claude-2": {Agent: "claude", Cwd: "/work/proj", Created: time.Now(), Submitted: c.md},
			})
			m := newReconcileManager(t, fb, path)
			if err := m.Reconcile(); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = m.Kill("claude-2") })
			s, ok := m.Get("claude-2")
			if !ok {
				t.Fatal("survivor not re-attached")
			}
			if got := submittedOf(s); got != c.want {
				t.Errorf("submitted=%v want %v", got, c.want)
			}
		})
	}
}

func TestReconcileOrphanRestoresAsSubmitted(t *testing.T) {
	fb := newFakeBackend()
	fb.seedLive("claude-3") // a socket with no sidecar entry at all
	m := newReconcileManager(t, fb, filepath.Join(t.TempDir(), "sessions.json"))
	if err := m.Reconcile(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = m.Kill("claude-3") })
	s, ok := m.Get("claude-3")
	if !ok {
		t.Fatal("orphan not adopted")
	}
	if !submittedOf(s) {
		t.Error("orphan-adopted session restored as never-submitted; want true")
	}
}

func TestSpawnPersistsSubmittedOnFirstEnter(t *testing.T) {
	fb := newFakeBackend()
	path := filepath.Join(t.TempDir(), "sessions.json")
	m := newReconcileManager(t, fb, path)
	s, err := m.Spawn(launcher.SpawnSpec{Agent: "claude", Cwd: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = m.Kill(s.ID) })
	md := m.sidecar.all()[s.ID]
	if md.Submitted == nil || *md.Submitted {
		t.Fatalf("spawn wrote Submitted=%v, want an explicit false", md.Submitted)
	}
	if _, err := s.Write([]byte("hi\r")); err != nil {
		t.Fatal(err)
	}
	re, err := openSidecar(path)
	if err != nil {
		t.Fatal(err)
	}
	if md := re.all()[s.ID]; md.Submitted == nil || !*md.Submitted {
		t.Fatalf("Submitted=%v on disk after the first Enter, want true", md.Submitted)
	}
}

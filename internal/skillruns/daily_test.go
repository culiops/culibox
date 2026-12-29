package skillruns

import (
	"os"
	"path/filepath"
	"testing"
)

// The daily read decodes a conversation in full only when a wanted skill ran in
// it: a big history would reach the time limit each day. What it says of a file
// stays the same.
func TestAConversationWithNoWantedRunIsNotDecoded(t *testing.T) {
	w := newWorld(t)
	note := filepath.Join(w.home, ".claude", "projects", "p", "memory", "n.md")
	const cut = `{"type":"user","uuid":"cut` + "\n"
	for name, c := range map[string]struct {
		text          string
		decoded       bool // a full read: it notes the writes of notes
		unread, lines int
	}{
		"another skill": {w.convo("a", sidA, w.proj).skill("other").say("s").wrote(note).String() + cut, false, 1, 0},
		"no skill":      {w.convo("b", sidA, w.proj).say("s").wrote(note).String(), false, 0, 0},
		"the skill":     {w.convo("c", sidA, w.proj).skill("z").say("s").wrote(note).String() + cut, true, 1, 1},
		"typed":         {w.convo("d", sidA, w.proj).command("z").say("s").wrote(note).String(), true, 0, 1},
	} {
		dir := t.TempDir()
		w.write(filepath.Join(dir, "f.jsonl"), c.text)
		root, err := os.OpenRoot(dir)
		if err != nil {
			t.Fatal(err)
		}
		defer root.Close()
		r, err := w.c.newReading(t.Context(), w.project())
		if err != nil {
			t.Fatal(err)
		}
		tr, size, over, err := r.claudeRead(transcript{tier: TierHost, root: root, rel: "f.jsonl"}, 1<<20,
			func(skill string) bool { return skill == "z" }, false)
		if err != nil || over || size != int64(len(c.text)) {
			t.Fatalf("%s: size %d of %d, over %v, %v", name, size, len(c.text), over, err)
		}
		messages := 0
		for _, run := range tr.Runs {
			messages += len(run.Messages)
			tr.Unread += run.Unread
		}
		if decoded := len(tr.Saved) > 0; decoded != c.decoded || tr.Unread != c.unread || messages != c.lines {
			t.Errorf("%s: decoded %v, unread %d, messages %d; want %v, %d, %d", name, decoded, tr.Unread, messages,
				c.decoded, c.unread, c.lines)
		}
	}
}

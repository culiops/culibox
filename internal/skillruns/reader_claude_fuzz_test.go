package skillruns

import (
	"bytes"
	"encoding/json"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/culiops/culibox/internal/hidden"
)

// FuzzReadClaude: no transcript panics the reader or gets past a limit.
func FuzzReadClaude(f *testing.F) {
	files, err := filepath.Glob("testdata/*.jsonl")
	if err != nil || len(files) == 0 {
		f.Fatal("no seeds", err)
	}
	for _, name := range files {
		b, err := os.ReadFile(name)
		if err != nil {
			f.Fatal(err)
		}
		f.Add(b)
	}
	f.Add([]byte(skillCall("ship") + loadedText("/home/u/s", "body") + said("a\u202eb") + typed("token\n: x\u200b")))
	f.Add([]byte(skillCall("ship") + loadedText("/home/u/s", "Press 1\ufe0f\u20e3 first.")))
	f.Add([]byte(skillCall("ship") + `{"type":"user","timestamp":"0000-01-01T00:00:00+23:00","message":{"role":"user","content":"x"}}`))

	f.Add([]byte(`{"type":"assistant","uuid":"w-1","sessionId":"11111111-aaaa-4aaa-8aaa-111111111111","message":{"id":"m","role":"assistant",` +
		`"content":[{"type":"tool_use","id":"call-1","name":"Write","input":{"file_path":"/home/u/memory/n.md"}}]}}` + "\n" +
		`{"type":"user","uuid":"w-2","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"call-1"}]}}` + "\n"))

	f.Fuzz(func(t *testing.T, data []byte) {
		tr, err := ReadClaude(bytes.NewReader(data), TierBox, func(string) bool { return true })
		if err != nil {
			t.Fatal(err)
		}
		if _, err := json.Marshal(tr); err != nil {
			t.Fatalf("records that cannot be written: %v", err)
		}
		if _, err := readClaudeStarts(bytes.NewReader(data), TierBox); err != nil {
			t.Fatal(err)
		}
		// Only a Host transcript proves a note, by a bare file name.
		host, err := ReadClaude(bytes.NewReader(data), TierHost, func(string) bool { return true })
		if err != nil || len(tr.Saved) != 0 || len(host.Saved) > maxSaved {
			t.Fatalf("saved: %v, %d of a box, %d of the Host", err, len(tr.Saved), len(host.Saved))
		}
		for n := range host.Saved {
			if !claudeSession.MatchString(n.Session) || !strings.HasSuffix(n.Name, ".md") || strings.Contains(n.Name, "/") || len(n.Name) > maxNoteName ||
				!path.IsAbs(n.Dir) || path.Base(n.Dir) != claudeMemoryDir || len(n.Dir) > maxFolderBytes {
				t.Fatalf("saved %q of %q", n.Name, n.Session)
			}
		}
		if len(tr.Runs) > maxRuns || len(tr.Texts) > maxTexts {
			t.Fatalf("%d runs, %d texts", len(tr.Runs), len(tr.Texts))
		}
		for sha, text := range tr.Texts {
			// A skill's text keeps a keycap and a joined emoji (safeReadText).
			if u := hidden.Unjoined(text); len(text) > maxLoadedBytes || sha != shaOf(text) || visible(u) != u || credential(text) {
				t.Fatalf("text of %d bytes under %s", len(text), sha)
			}
		}
		for _, r := range tr.Runs {
			if !safeSkill(r.Skill) || r.Session != noSession && !claudeSession.MatchString(r.Session) || len(r.ID) > maxNameBytes+8 || len(r.BaseDir) > maxFolderBytes {
				t.Fatalf("names: %q %q %q, dir of %d", r.Skill, r.Session, r.ID, len(r.BaseDir))
			}
			if r.Tier != TierBox || len(r.Messages) > maxRunMessages {
				t.Fatalf("tier %q, %d messages", r.Tier, len(r.Messages))
			}
			if _, ok := tr.Texts[r.TextSHA]; !ok && r.TextSHA != "" && r.LeftOut == 0 {
				t.Fatalf("no text %q", r.TextSHA)
			}
			if !slices.Contains([]string{EndedNextSkill, EndedClear, EndedMessages, EndedSessionEnd}, r.Ended) {
				t.Fatalf("ended %q", r.Ended)
			}
			for _, m := range r.Messages {
				if !slices.Contains([]string{HowTyped, HowQueued, HowAccepted, HowPicked, HowUnknown}, m.How) {
					t.Fatalf("how %q", m.How)
				}
				for _, s := range []struct {
					text string
					max  int
				}{{m.Before, maxBeforeRunes}, {m.Text, maxTextRunes}} {
					if utf8.RuneCountInString(s.text) > s.max || !utf8.ValidString(s.text) || visible(s.text) != s.text {
						t.Fatalf("not clean: %d runes of %d, %q", utf8.RuneCountInString(s.text), s.max, s.text)
					}
				}
			}
		}
	})
}

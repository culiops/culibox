package skillruns

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"unicode/utf8"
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
	f.Add([]byte(skillCall("ship") + `{"type":"user","timestamp":"0000-01-01T00:00:00+23:00","message":{"role":"user","content":"x"}}`))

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
		if len(tr.Runs) > maxRuns || len(tr.Texts) > maxTexts {
			t.Fatalf("%d runs, %d texts", len(tr.Runs), len(tr.Texts))
		}
		for sha, text := range tr.Texts {
			if len(text) > maxLoadedBytes || sha != shaOf(text) || visible(text) != text || credential(text) {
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

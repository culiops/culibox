package session

import (
	"encoding/json"
	"slices"
	"strings"

	"github.com/culiops/culibox/internal/mask"
)

// claudeOwnMarks start the user records Claude Code writes about work of its own: no
// message of the person's, so the turn goes on.
var claudeOwnMarks = []string{"<task-notification>", claudeInterrupted}

// peekPage is lastPageOf for the last turn in lines, the end of a transcript: what the
// agent said and the .html files it wrote since the person's last message. A write
// counts once its result says it worked.
func peekPage(lines []string) (page, spare string) {
	var text string
	var written []string
	worked := map[string]bool{}
	for i := len(lines) - 1; i >= 0; i-- {
		var rec struct {
			claudeRec
			IsCompactSummary bool `json:"isCompactSummary"`
		}
		if json.Unmarshal([]byte(lines[i]), &rec) != nil || !rec.spoken(false) || rec.IsMeta || rec.IsCompactSummary {
			continue
		}
		bs := contentBlocks(rec.Message.Content)
		if rec.Message.Role == "user" {
			result := false
			for _, b := range bs {
				if b.Type == "tool_result" {
					result = true
					worked[b.ToolUseID] = !b.IsError
				}
			}
			if w := strings.TrimSpace(rec.words()); !result && w != "" && !startsWithAny(w, claudeLocalMarks) && !startsWithAny(w, claudeOwnMarks) {
				break
			}
			continue
		}
		for j := len(bs) - 1; j >= 0; j-- {
			switch b := bs[j]; {
			case b.Type == "text" && text == "":
				text = strings.TrimSpace(b.Text)
			case b.Type == "tool_use" && worked[b.ID] && (b.Name == "Write" || b.Name == "Edit" || b.Name == "MultiEdit"):
				var in struct {
					FilePath string `json:"file_path"`
				}
				if json.Unmarshal(b.Input, &in) == nil && in.FilePath != "" {
					written = append(written, in.FilePath)
				}
			}
		}
	}
	slices.Reverse(written)
	page, spare = lastPageOf(text, written)
	return mask.Display(page), mask.Display(spare)
}

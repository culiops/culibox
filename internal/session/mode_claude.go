package session

import (
	"bytes"
	"encoding/json"
	"os"

	"github.com/culiops/culibox/internal/config"
)

// claudeLastMode is the permission mode that Claude Code was in last, in the words
// of config.PermissionModeKey, from the end of its transcript; "" when that does not
// say. Every message a person sends has the mode it was sent in. Some versions also
// write a record of its own, after a turn and when they end (measured on 2.1.356).
func claudeLastMode(tail []byte) string {
	lines := bytes.Split(tail, []byte("\n"))
	for i := len(lines) - 1; i >= 0; i-- {
		if !bytes.Contains(lines[i], []byte(`"permissionMode"`)) {
			continue
		}
		var rec struct {
			Type      string `json:"type"`
			Mode      string `json:"permissionMode"`
			Sidechain bool   `json:"isSidechain"` // a subagent's
		}
		if json.Unmarshal(lines[i], &rec) != nil || rec.Mode == "" || rec.Sidechain || rec.Type != "permission-mode" && rec.Type != "user" {
			continue
		}
		if rec.Mode == "default" {
			return config.ManualMode
		}
		return rec.Mode
	}
	return ""
}

// claudeModeIn is claudeLastMode of transcript f. It looks further back only when the
// end does not say: one long turn can be megabytes.
func claudeModeIn(f *os.File, fi os.FileInfo) string {
	for _, n := range []int64{usageTailBytes, 4 << 20, 64 << 20} {
		tail, err := readTail(f, fi, n)
		if err != nil {
			return ""
		}
		if mode := claudeLastMode(tail); mode != "" || fi.Size() <= n {
			return mode
		}
	}
	return ""
}

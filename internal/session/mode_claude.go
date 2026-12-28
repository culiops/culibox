package session

import (
	"bytes"
	"encoding/json"

	"github.com/culiops/culibox/internal/config"
)

// claudeLastMode is the permission mode that Claude Code was in, in the words of
// config.PermissionModeKey, from the end of its transcript; "" when that does not
// say. It writes the mode down after a turn and when it ends (measured on 2.1.356).
func claudeLastMode(tail []byte) string {
	lines := bytes.Split(tail, []byte("\n"))
	for i := len(lines) - 1; i >= 0; i-- {
		if !bytes.Contains(lines[i], []byte(`"permission-mode"`)) {
			continue
		}
		var rec struct {
			Type string `json:"type"`
			Mode string `json:"permissionMode"`
		}
		if json.Unmarshal(lines[i], &rec) != nil || rec.Type != "permission-mode" {
			continue
		}
		if rec.Mode == "default" {
			return config.ManualMode
		}
		return rec.Mode
	}
	return ""
}

package session

import (
	"bytes"
	"encoding/json"
	"os"

	"github.com/culiops/culibox/internal/config"
)

// claudeLastMode is the last permission mode in lines of a Claude Code transcript, in
// the words of config.PermissionModeKey; "" without one. Every message a person sends
// has the mode it was sent in; record says that it is from a record of its own.
func claudeLastMode(tail []byte) (mode string, record bool) {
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
			rec.Mode = config.ManualMode
		}
		return rec.Mode, rec.Type != "user"
	}
	return "", false
}

// claudeModeAtEnd is the mode that Claude Code was in when it ended, from its
// transcript f, which was before bytes long when it was told to. It writes a record
// then, also of a change that no message followed (SIGTERM, measured on 2.1.356 and
// 2.1.358). Without that one it is the last mode the end of f has, and not sure.
func claudeModeAtEnd(f *os.File, fi os.FileInfo, before int64) (mode string, sure bool) {
	if n := min(fi.Size()-before, usageTailBytes); n > 0 {
		if tail, err := readTail(f, fi, n); err == nil {
			if mode, record := claudeLastMode(tail); record {
				return mode, true
			}
		}
	}
	for _, n := range []int64{usageTailBytes, 8 << 20} { // one long turn can be megabytes
		tail, err := readTail(f, fi, n)
		if err != nil {
			return "", false
		}
		if mode, _ := claudeLastMode(tail); mode != "" || fi.Size() <= n {
			return mode, false
		}
	}
	return "", false
}

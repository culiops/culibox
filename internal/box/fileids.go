package box

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
)

// bornID is the identity one checked mount had on the host when its box was
// created (#400): what the box's bind actually holds, to be told from what the
// host path shows now.
type bornID struct {
	Box, Host string
	ID        FileID
}

// bornWire is bornID as it is written in LabelFileIDs.
type bornWire struct {
	Box  string `json:"b"`
	Host string `json:"h"`
	ID   string `json:"i"`
}

// encodeFileIDs is the value of LabelFileIDs: a compact JSON array with one
// entry per mount that is identity-checked and has an ID, "" when there is none.
// The workspace is left out: its identity is checked by its own rules, and its
// path is already the box's workspace label. json.Marshal escapes every control
// character, so the value is one line, which inspect's line-based output needs.
func encodeFileIDs(ms []Mount) string {
	var ws []bornWire
	for _, mt := range ms {
		if !mt.CheckID || mt.ID == nil || mt.kind == mountWorkspace {
			continue
		}
		ws = append(ws, bornWire{Box: mt.Box, Host: mt.Host, ID: fmt.Sprintf("%d:%d", mt.ID.Dev, mt.ID.Ino)})
	}
	if len(ws) == 0 {
		return ""
	}
	b, err := json.Marshal(ws)
	if err != nil {
		return ""
	}
	return string(b)
}

// decodeFileIDs reads a LabelFileIDs value. Any entry it cannot read fails the
// whole label: a partly read record would pass a mount that was never compared.
func decodeFileIDs(s string) ([]bornID, error) {
	var ws []bornWire
	if err := json.Unmarshal([]byte(s), &ws); err != nil {
		return nil, fmt.Errorf("box: unreadable %s label: %w", LabelFileIDs, err)
	}
	out := make([]bornID, 0, len(ws))
	for _, w := range ws {
		dev, ino, ok := strings.Cut(w.ID, ":")
		d, derr := strconv.ParseUint(dev, 10, 64)
		i, ierr := strconv.ParseUint(ino, 10, 64)
		if !ok || derr != nil || ierr != nil {
			return nil, fmt.Errorf("box: unreadable identity %q in the %s label", w.ID, LabelFileIDs)
		}
		out = append(out, bornID{Box: w.Box, Host: w.Host, ID: FileID{Dev: d, Ino: i}})
	}
	return out, nil
}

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

// bornWire is bornID as it is written in LabelFileIDs. The paths are []byte, so
// encoding/json writes them as base64: a path is bytes, not necessarily UTF-8,
// and a string field would silently turn an invalid byte into U+FFFD, so the
// recorded path would never equal the live one (or two paths would collapse).
type bornWire struct {
	Box  []byte `json:"b"`
	Host []byte `json:"h"`
	ID   string `json:"i"`
}

// encodeFileIDs is the value of LabelFileIDs: a compact JSON array with one
// entry per mount that is identity-checked and has an ID, "" when there is none.
// The workspace is left out: its identity is checked by its own rules, and its
// path is already the box's workspace label. Paths are base64 inside the JSON,
// so they round-trip byte for byte and the value is one line, which inspect's
// line-based output needs.
func encodeFileIDs(ms []Mount) string {
	var ws []bornWire
	for _, mt := range ms {
		if !mt.CheckID || mt.ID == nil || mt.kind == mountWorkspace {
			continue
		}
		ws = append(ws, bornWire{Box: []byte(mt.Box), Host: []byte(mt.Host), ID: fmt.Sprintf("%d:%d", mt.ID.Dev, mt.ID.Ino)})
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
		out = append(out, bornID{Box: string(w.Box), Host: string(w.Host), ID: FileID{Dev: d, Ino: i}})
	}
	return out, nil
}

package box

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"slices"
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
	ID   string `json:"i"` // "<dev>:<ino>"
	// Birth is FileID.Birth, nanoseconds since the epoch; absent when unknown.
	Birth int64 `json:"t,omitempty"`
}

// encodeFileIDs is the value of LabelFileIDs: a compact JSON array with one
// entry per mount that is identity-checked and has an ID, "[]" when there is
// none. Every box this build creates carries it, so a box without it is an
// older CuliBox's (see reuseRecord). The workspace is left out: its identity is
// checked by its own rules, and its path is already the box's workspace label.
// Paths are base64 inside the JSON, so they round-trip byte for byte and the
// value is one line, which inspect's line-based output needs.
func encodeFileIDs(ms []Mount) string {
	ws := []bornWire{}
	for _, b := range bornIDs(ms) {
		ws = append(ws, bornWire{Box: []byte(b.Box), Host: []byte(b.Host),
			ID: fmt.Sprintf("%d:%d", b.ID.Dev, b.ID.Ino), Birth: b.ID.Birth})
	}
	b, err := json.Marshal(ws)
	if err != nil {
		// Unreachable (bytes, a string and an int always marshal). An empty
		// record fails closed: every checked mount is then missing from it.
		return "[]"
	}
	return string(b)
}

// bornIDs is what a box made with the mounts ms records about them: one entry
// for each identity-checked mount that has an ID, the workspace left out (see
// encodeFileIDs). Never nil.
func bornIDs(ms []Mount) []bornID {
	out := []bornID{}
	for _, mt := range ms {
		if !mt.CheckID || mt.ID == nil || mt.kind == mountWorkspace {
			continue
		}
		out = append(out, bornID{Box: mt.Box, Host: mt.Host, ID: *mt.ID})
	}
	return out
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
		if !ok || derr != nil || ierr != nil || w.Birth < 0 {
			return nil, fmt.Errorf("box: unreadable identity %q in the %s label", w.ID, LabelFileIDs)
		}
		out = append(out, bornID{Box: string(w.Box), Host: string(w.Host), ID: FileID{Dev: d, Ino: i, Birth: w.Birth}})
	}
	return out, nil
}

// fileIDsComplete reports whether ids, a running box's LabelFileIDs record, can
// be compared with the spawn's mounts ms: no in-box path is recorded twice, and
// every mount of ms the box recorded when it was created has its entry. That is
// each identity-checked mount but the workspace that carries an identity, which
// with a box VM (vm) every such mount does by then (fillMountIDs). A record that
// fails this is treated as one that cannot be read: fail closed, since a mount
// with no entry would be compared with nothing. A mount the box does not have at
// all never gets here: reuseMounts refuses or recreates the box first.
func fileIDsComplete(ms []Mount, ids []bornID, vm bool) bool {
	seen := map[string]bool{}
	for _, b := range ids {
		k := filepath.Clean(b.Box)
		if seen[k] {
			return false
		}
		seen[k] = true
	}
	for _, mt := range ms {
		if mt.CheckID && mt.kind != mountWorkspace && (mt.ID != nil || vm) && !seen[filepath.Clean(mt.Box)] {
			return false
		}
	}
	return true
}

// withBorn returns ms with born set on each mount whose in-box path ids records:
// the identity that mount's bind was made on, which checkMountIDs compares with
// what the box shows. A copy: the caller's slice is never written to.
func withBorn(ms []Mount, ids []bornID) []Mount {
	if len(ids) == 0 {
		return ms
	}
	out := slices.Clone(ms)
	for i := range out {
		for _, b := range ids {
			if filepath.Clean(b.Box) == filepath.Clean(out[i].Box) {
				id := b.ID
				out[i].born = &id
				break
			}
		}
	}
	return out
}

// bornOnly is one mount for each entry of ids that no mount of ms is at: a bind
// the box was made with that this spawn does not ask for. A guard deleted on the
// host is one (no guard is derived for a missing file), and its bind is gone
// from the box too. Each carries only born, so checkMountIDs compares it in the
// box with the identity it was made on and nothing else. One nested in the
// workspace ws is named as a guard when refused.
func bornOnly(ms []Mount, ids []bornID, ws string) []Mount {
	var out []Mount
	for _, b := range ids {
		if slices.ContainsFunc(ms, func(mt Mount) bool { return filepath.Clean(mt.Box) == filepath.Clean(b.Box) }) {
			continue
		}
		id := b.ID
		kind := mountExtra
		if nestedIn(b.Box, ws) {
			kind = mountGuard
		}
		out = append(out, Mount{Host: b.Host, Box: b.Box, born: &id, kind: kind})
	}
	return out
}

// nestedBorn is the entries of ids whose in-box path is strictly inside the
// workspace ws: the binds the kernel detaches when their host path is replaced,
// moved aside or deleted, because their mount point is in the workspace's own
// mount. A bind outside the workspace has its mount point in the box's own
// filesystem, so it keeps the file it was made on whatever happens to the host
// path (and reuse refuses a changed one by its own compare). It is what the
// periodic check keeps (CheckGuards); the label keeps every entry. An empty ws
// (a box whose workspace is unknown) keeps none. Never nil.
func nestedBorn(ids []bornID, ws string) []bornID {
	out := []bornID{}
	if ws == "" {
		return out
	}
	for _, b := range ids {
		if nestedIn(b.Box, ws) {
			out = append(out, b)
		}
	}
	return out
}

// nestedIn reports whether p is strictly inside dir, path-wise.
func nestedIn(p, dir string) bool {
	return pathWithin(p, dir, false) && filepath.Clean(p) != filepath.Clean(dir)
}

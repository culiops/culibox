package memhome

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"regexp"
	"strings"
	"syscall"
	"unicode/utf8"

	"github.com/culiops/culibox/internal/boxread"
)

// The managed host-memory block at the top of a box's MEMORY.md.
const (
	BlockStart    = "<!-- culibox:host-memory start: read-only notes from host sessions, in host/. CuliBox replaces this block at every session start; add your own lines below the end marker. -->"
	BlockEnd      = "<!-- culibox:host-memory end -->"
	BlockMaxLines = 150
	BlockMaxBytes = 16 << 10

	indexReadMax = 1 << 20
)

var relMDLink = regexp.MustCompile(`\]\(([^)\s#/][^)\s]*\.md)\)`)

// linkTarget returns the first relative .md link target of a line.
func linkTarget(line string) string {
	for _, m := range relMDLink.FindAllStringSubmatch(line, -1) {
		if !strings.Contains(m[1], "://") {
			return m[1]
		}
	}
	return ""
}

func rewriteLinks(line string) string {
	return relMDLink.ReplaceAllStringFunc(line, func(s string) string {
		m := relMDLink.FindStringSubmatch(s)
		if strings.Contains(m[1], "://") {
			return s
		}
		return "](host/" + m[1] + ")"
	})
}

func pointer(n int) string {
	return fmt.Sprintf("- [More host notes](host/MEMORY.md) — %d more index lines", n)
}

// HostBlock builds the managed block from a host MEMORY.md: relative .md links
// are pointed into host/, lines whose first link targets an excluded name are
// dropped, and the block stays within BlockMaxLines and BlockMaxBytes (markers
// and the pointer to the rest included). It returns nil when index is nil. The
// result has no trailing newline.
func HostBlock(index []byte, exclude map[string]bool) []byte {
	if index == nil {
		return nil
	}
	var kept []string
	for _, l := range strings.Split(string(index), "\n") {
		l = strings.TrimRight(l, "\r")
		if l == BlockStart || l == BlockEnd || strings.TrimSpace(l) == "" {
			continue
		}
		if t := linkTarget(l); t != "" && exclude[t] {
			continue
		}
		kept = append(kept, rewriteLinks(l))
	}
	out := []string{BlockStart}
	size := len(BlockStart) + 1 + len(BlockEnd) + 1 // each line and the end marker end in a newline on disk
	for i, l := range kept {
		rest := len(kept) - i
		need, needB := 1, len(l)+1
		if rest > 1 { // keep room for the pointer
			p := pointer(rest - 1)
			need, needB = need+1, needB+len(p)+1
		}
		if len(out)+need+1 > BlockMaxLines || size+needB > BlockMaxBytes {
			out = append(out, pointer(rest))
			break
		}
		out, size = append(out, l), size+len(l)+1
	}
	out = append(out, BlockEnd)
	return []byte(strings.Join(out, "\n"))
}

// blockSpan finds the managed block: the last start marker before the first end
// marker. It returns the byte offsets [from, to) where to is just past the end
// marker's line terminator, or ok=false when there is no complete block.
func blockSpan(b []byte) (from, to int, ok bool) {
	pos, start := 0, -1
	for pos <= len(b) {
		nl := bytes.IndexByte(b[pos:], '\n')
		end := len(b)
		next := len(b) + 1
		if nl >= 0 {
			end, next = pos+nl, pos+nl+1
		}
		line := strings.TrimRight(string(b[pos:end]), "\r")
		switch {
		case line == BlockStart:
			start = pos
		case line == BlockEnd && start >= 0:
			if next > len(b) {
				next = len(b)
			}
			return start, next, true
		}
		pos = next
	}
	return 0, 0, false
}

// BoxLines returns the part of a box MEMORY.md outside the managed block.
func BoxLines(index []byte) []byte {
	from, to, ok := blockSpan(index)
	if !ok {
		return index
	}
	return append(append([]byte{}, index[:from]...), index[to:]...)
}

// readIndex reads dirRel/MEMORY.md under conv: absent is (nil, false, nil); a
// symlink, a non-regular file or a file over 1 MiB is an error.
func readIndex(conv *os.Root, dirRel string) ([]byte, bool, error) {
	rel := path.Join(dirRel, "MEMORY.md")
	fi, err := conv.Lstat(rel)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	if !fi.Mode().IsRegular() {
		return nil, false, fmt.Errorf("memhome: %s is not a regular file", rel)
	}
	f, _, ok := boxread.OpenIn(conv, rel)
	if !ok {
		return nil, false, fmt.Errorf("memhome: cannot open %s", rel)
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, indexReadMax+1))
	if err != nil {
		return nil, false, err
	}
	if len(b) > indexReadMax {
		return nil, false, fmt.Errorf("memhome: %s is over 1 MiB", rel)
	}
	return b, true, nil
}

// ensureDirs makes every component of dirRel a real directory under conv,
// creating missing ones 0700, never going through a symlink.
func ensureDirs(conv *os.Root, dirRel string, create bool) (exists bool, err error) {
	cur := ""
	for _, c := range strings.Split(dirRel, "/") {
		cur = path.Join(cur, c)
		fi, err := conv.Lstat(cur)
		if errors.Is(err, fs.ErrNotExist) {
			if !create {
				return false, nil
			}
			if err := conv.Mkdir(cur, 0o700); err != nil {
				return false, err
			}
			continue
		}
		if err != nil {
			return false, err
		}
		if !fi.IsDir() {
			return false, fmt.Errorf("memhome: %s is not a directory", cur)
		}
	}
	return true, nil
}

// WriteBlock puts block at the top of dirRel/MEMORY.md ("<slug>/memory") under
// conv and keeps everything outside the old block byte for byte. A nil block
// removes an existing block. It reports whether the file changed.
func WriteBlock(conv *os.Root, dirRel string, block []byte) (changed bool, err error) {
	exists, err := ensureDirs(conv, dirRel, block != nil)
	if err != nil || !exists {
		return false, err
	}
	old, had, err := readIndex(conv, dirRel)
	if err != nil {
		return false, err
	}
	var next []byte
	if block != nil {
		next = append(append(append([]byte{}, block...), '\n'), BoxLines(old)...)
	} else {
		next = BoxLines(old)
	}
	if had && bytes.Equal(old, next) {
		return false, nil
	}
	if !had && len(next) == 0 {
		return false, nil
	}
	if err := writeReplace(conv, path.Join(dirRel, "MEMORY.md"), next); err != nil {
		return false, err
	}
	return true, nil
}

// IndexEntry is one index line holding a relative markdown link, with its
// (first) target.
type IndexEntry struct{ Line, Target string }

var anyRelLink = regexp.MustCompile(`\]\(([^)\s#/][^)\s]*)\)`)
var urlScheme = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9+.-]*:`)

// IndexLinks lists every line of index that holds a relative markdown link
// (not a URL, an anchor or an absolute path), with the first such target. It
// looks at every line, the managed block included.
func IndexLinks(index []byte) []IndexEntry {
	var out []IndexEntry
	for _, l := range strings.Split(string(index), "\n") {
		l = strings.TrimRight(l, "\r")
		for _, m := range anyRelLink.FindAllStringSubmatch(l, -1) {
			if urlScheme.MatchString(m[1]) {
				continue
			}
			out = append(out, IndexEntry{Line: l, Target: m[1]})
			break
		}
	}
	return out
}

// LineTargets lists every relative link target of line (not a URL, an anchor
// or an absolute path), in order, as written (percent-escapes kept).
func LineTargets(line string) []string {
	var out []string
	for _, m := range anyRelLink.FindAllStringSubmatch(line, -1) {
		if !urlScheme.MatchString(m[1]) {
			out = append(out, m[1])
		}
	}
	return out
}

var linkEscaper = strings.NewReplacer("%", "%25", " ", "%20", "(", "%28", ")", "%29")

// LinkPath is a note file name as a markdown link target: "%", space and
// parentheses percent-escaped, so a name like "ghi chú.md" stays one link.
func LinkPath(name string) string { return linkEscaper.Replace(name) }

// RewriteLinkTarget changes every link `](from)` in line to `](to)`.
func RewriteLinkTarget(line, from, to string) string {
	return strings.ReplaceAll(line, "]("+from+")", "]("+to+")")
}

const indexLineMax = 300

// cleanLine drops control characters, Unicode line and paragraph separators
// and bidi controls (the set clone.Sanitize replaces), and caps the line at indexLineMax bytes
// on a rune boundary.
func cleanLine(s string) string {
	s = strings.Map(func(r rune) rune {
		switch {
		case r < 0x20, r == 0x7f, r >= 0x80 && r < 0xa0, // C0, DEL, C1
			r == 0x2028, r == 0x2029, // line and paragraph separators
			r >= 0x202a && r <= 0x202e, r >= 0x2066 && r <= 0x2069: // bidi embeddings, overrides, isolates
			return -1
		}
		return r
	}, s)
	if len(s) > indexLineMax {
		s = s[:indexLineMax]
		for !utf8.ValidString(s) {
			s = s[:len(s)-1]
		}
	}
	return s
}

// noteDescription reads `description:` from a note's front matter.
func noteDescription(note []byte) string {
	s := string(note)
	if !strings.HasPrefix(s, "---\n") {
		return ""
	}
	rest := s[4:]
	end := strings.Index(rest, "\n---")
	if end < 0 {
		return ""
	}
	for _, l := range strings.Split(rest[:end], "\n") {
		if v, ok := strings.CutPrefix(l, "description:"); ok {
			return strings.Trim(strings.TrimSpace(v), `"'`)
		}
	}
	return ""
}

var anyLink = regexp.MustCompile(`\]\(([^)]*)\)`)

// onlyLinksTo reports whether every markdown link in line points at name, so a
// box line that also points elsewhere (../../x, /etc/passwd, a URL) is never
// copied to the host.
func onlyLinksTo(line, name string) bool {
	for _, m := range anyLink.FindAllStringSubmatch(line, -1) {
		if m[1] != name {
			return false
		}
	}
	return true
}

// IndexLine is the index line for a note the box wrote as boxName that lands
// on the host as hostName: the box's own line (outside the managed block) with
// its target renamed, or a generated "- [stem](hostName) — description".
func IndexLine(boxIndex []byte, boxName, hostName string, note []byte) string {
	for _, l := range strings.Split(string(BoxLines(boxIndex)), "\n") {
		l = strings.TrimRight(l, "\r")
		if linkTarget(l) == boxName && onlyLinksTo(l, boxName) {
			return cleanLine(RewriteLinkTarget(l, boxName, hostName))
		}
	}
	return NoteLine(boxName, hostName, note, "box note")
}

// NoteLine is a generated index line for a note named name that lands as
// hostName: "- [stem](hostName) — description", the description read from the
// note's front matter, else fallback.
func NoteLine(name, hostName string, note []byte, fallback string) string {
	desc := cleanLine(noteDescription(note))
	if len(desc) > 120 {
		desc = desc[:120]
		for !utf8.ValidString(desc) {
			desc = desc[:len(desc)-1]
		}
	}
	if desc == "" {
		desc = fallback
	}
	return cleanLine("- [" + strings.TrimSuffix(name, ".md") + "](" + hostName + ") — " + desc)
}

// AppendIndexLine appends line to dst/MEMORY.md on a line of its own, creating
// the file 0600. A symlink or non-regular MEMORY.md is refused.
func AppendIndexLine(dst *os.Root, line string) error {
	line = cleanLine(line)
	fi, err := dst.Lstat("MEMORY.md")
	needNL := false
	switch {
	case errors.Is(err, fs.ErrNotExist):
	case err != nil:
		return err
	case !fi.Mode().IsRegular():
		return errors.New("memhome: MEMORY.md is not a regular file")
	default:
		if fi.Size() > 0 {
			rf, _, ok := boxread.OpenIn(dst, "MEMORY.md")
			if !ok {
				return errors.New("memhome: cannot read MEMORY.md")
			}
			var last [1]byte
			_, rerr := rf.ReadAt(last[:], fi.Size()-1)
			rf.Close()
			if rerr != nil {
				return rerr
			}
			needNL = last[0] != '\n'
		}
	}
	f, err := dst.OpenFile("MEMORY.md", os.O_WRONLY|os.O_APPEND|os.O_CREATE|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return err
	}
	if !st.Mode().IsRegular() {
		return errors.New("memhome: MEMORY.md is not a regular file")
	}
	out := line + "\n"
	if needNL {
		out = "\n" + out
	}
	_, err = f.Write([]byte(out))
	return err
}

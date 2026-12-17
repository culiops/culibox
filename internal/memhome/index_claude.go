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
	size := len(BlockStart) + 1 + len(BlockEnd)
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

package memhome

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"io"
	"io/fs"
	"os"
	"regexp"
	"strings"

	"github.com/culiops/culibox/internal/boxread"
)

// ErrBadName means a candidate note name is not acceptable.
var ErrBadName = errors.New("memhome: bad note name")

// ErrNoRoom means every candidate name for a note was taken by other content.
var ErrNoRoom = errors.New("memhome: every candidate note name is taken")

// NoteMax is the largest note CopyNote callers should accept (spec: 256 KiB).
const NoteMax = 256 << 10

var noteNameRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,200}\.md$`)

// NoteNameOK reports whether name is an acceptable note file name. MEMORY.md, in any letter case, is
// the index (a case-insensitive disk would make it the same file), not a note.
func NoteNameOK(name string) bool {
	return !strings.EqualFold(name, "MEMORY.md") && noteNameRE.MatchString(name)
}

// ownNameMax is the longest file name most file systems take (bytes).
const ownNameMax = 255

// OwnNoteNameOK reports whether name may be a note a person's own Claude Code
// session wrote, which keeps any name a file can have: it refuses only an
// empty name, "." and "..", a path separator, a control character, a name
// longer than 255 bytes, and MEMORY.md in any letter case (the index).
func OwnNoteNameOK(name string) bool {
	if name == "" || name == "." || name == ".." || len(name) > ownNameMax || strings.EqualFold(name, "MEMORY.md") {
		return false
	}
	for _, r := range name {
		if r == '/' || r == '\\' || r < 0x20 || r == 0x7f {
			return false
		}
	}
	return true
}

// PickName is the name CopyOwnNote would use for data, without writing: the
// first of names that is free (same false) or holds equal bytes (same true).
// Every name taken by other content: ErrNoRoom.
func PickName(dst *os.Root, names []string, data []byte) (name string, same bool, err error) {
	for _, n := range names {
		if !OwnNoteNameOK(n) {
			return "", false, ErrBadName
		}
		exists, eq, err := existing(dst, n, data)
		if err != nil {
			return "", false, err
		}
		if !exists || eq {
			return n, eq, nil
		}
	}
	return "", false, ErrNoRoom
}

// CopyOwnNote is CopyNote for a person's own note: names are checked with
// OwnNoteNameOK, and no size cap applies here (the caller sets one).
func CopyOwnNote(dst *os.Root, names []string, data []byte) (written string, same bool, err error) {
	return copyNote(dst, names, data, OwnNoteNameOK)
}

// SHA is the lowercase hex sha256 of b.
func SHA(b []byte) string { return sha(b) }

// ClashNames returns name followed by name with each suffix inserted before the
// extension: "<stem>.<suffix>.md".
func ClashNames(name string, suffixes ...string) []string {
	out := []string{name}
	stem := strings.TrimSuffix(name, ".md")
	for _, s := range suffixes {
		out = append(out, stem+"."+s+".md")
	}
	return out
}

// hookBeforeLink lets a test race a writer in between CopyNote's check and link.
var hookBeforeLink func(name string)

// existing reports whether name exists under dst and, when it is a regular
// file, whether its bytes equal data. A symlink or other type is "exists, not same".
func existing(dst *os.Root, name string, data []byte) (exists, same bool, err error) {
	fi, err := dst.Lstat(name)
	if errors.Is(err, fs.ErrNotExist) {
		return false, false, nil
	}
	if err != nil {
		return false, false, err
	}
	if !fi.Mode().IsRegular() || fi.Size() != int64(len(data)) {
		return true, false, nil
	}
	f, _, ok := boxread.OpenIn(dst, name)
	if !ok {
		return true, false, nil
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, int64(len(data))+1))
	if err != nil {
		return true, false, nil
	}
	return true, bytes.Equal(b, data), nil
}

// CopyNote writes data under the first of names that is free, never replacing
// a file: a name that holds equal bytes is reported as same, a name that holds
// anything else (or a link) is skipped. All taken: ErrNoRoom.
func CopyNote(dst *os.Root, names []string, data []byte) (written string, same bool, err error) {
	return copyNote(dst, names, data, NoteNameOK)
}

func copyNote(dst *os.Root, names []string, data []byte, nameOK func(string) bool) (written string, same bool, err error) {
	var tmp string
	defer func() {
		if tmp != "" {
			_ = dst.Remove(tmp)
		}
	}()
	for _, name := range names {
		if !nameOK(name) {
			return "", false, ErrBadName
		}
		exists, eq, err := existing(dst, name, data)
		if err != nil {
			return "", false, err
		}
		if exists {
			if eq {
				return name, true, nil
			}
			continue
		}
		if tmp == "" {
			if tmp, err = writeTemp(dst, "", data); err != nil {
				tmp = ""
				return "", false, err
			}
		}
		if hookBeforeLink != nil {
			hookBeforeLink(name)
		}
		err = dst.Link(tmp, name)
		if err == nil {
			return name, false, nil
		}
		if !errors.Is(err, fs.ErrExist) {
			return "", false, err
		}
		// Somebody else got there first: compare what they wrote.
		if _, eq, err := existing(dst, name, data); err != nil {
			return "", false, err
		} else if eq {
			return name, true, nil
		}
	}
	return "", false, ErrNoRoom
}

// writeTemp creates a private random temp file ".tmp-<rand>" in dir ("" or
// "a/b/") under dst, O_EXCL, 0600, and returns its path.
func writeTemp(dst *os.Root, dir string, data []byte) (string, error) {
	for i := 0; i < 5; i++ {
		var r [6]byte
		if _, err := rand.Read(r[:]); err != nil {
			return "", err
		}
		tmp := dir + ".tmp-" + hex.EncodeToString(r[:])
		f, err := dst.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if errors.Is(err, fs.ErrExist) {
			continue
		}
		if err != nil {
			return "", err
		}
		_, err = f.Write(data)
		if err == nil {
			err = f.Chmod(0o600)
		}
		if cerr := f.Close(); err == nil {
			err = cerr
		}
		if err != nil {
			_ = dst.Remove(tmp)
			return "", err
		}
		return tmp, nil
	}
	return "", errors.New("memhome: cannot create a temp file")
}

// ReplaceNote replaces dst/name with data only when the current content's SHA
// is wantSHA (the copy was never edited). It reports whether it replaced.
func ReplaceNote(dst *os.Root, name string, data []byte, wantSHA string) (bool, error) {
	if !NoteNameOK(name) {
		return false, ErrBadName
	}
	fi, err := dst.Lstat(name)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if !fi.Mode().IsRegular() || fi.Size() > NoteMax {
		return false, nil
	}
	f, _, ok := boxread.OpenIn(dst, name)
	if !ok {
		return false, nil
	}
	cur, err := io.ReadAll(io.LimitReader(f, NoteMax+1))
	f.Close()
	if err != nil || SHA(cur) != wantSHA {
		return false, nil
	}
	if err := writeReplace(dst, name, data); err != nil {
		return false, err
	}
	return true, nil
}

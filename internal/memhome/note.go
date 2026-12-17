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
	"syscall"

	"github.com/culiops/culibox/internal/boxread"
)

// ErrNoRoom means every candidate name for a note was taken by other content.
var ErrNoRoom = errors.New("memhome: every candidate note name is taken")

// NoteMax is the largest note CopyNote callers should accept (spec: 256 KiB).
const NoteMax = 256 << 10

var noteNameRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,200}\.md$`)

// NoteNameOK reports whether name is an acceptable note file name. MEMORY.md is
// the index, not a note.
func NoteNameOK(name string) bool {
	return name != "MEMORY.md" && noteNameRE.MatchString(name)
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
	var tmp string
	defer func() {
		if tmp != "" {
			_ = dst.Remove(tmp)
		}
	}()
	for _, name := range names {
		if !NoteNameOK(name) {
			continue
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
			if tmp, err = writeTemp(dst, data); err != nil {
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

func writeTemp(dst *os.Root, data []byte) (string, error) {
	for i := 0; i < 5; i++ {
		var r [6]byte
		if _, err := rand.Read(r[:]); err != nil {
			return "", err
		}
		tmp := ".tmp-" + hex.EncodeToString(r[:])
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
		return false, errors.New("memhome: bad note name")
	}
	fi, err := dst.Lstat(name)
	if err != nil || !fi.Mode().IsRegular() || fi.Size() > NoteMax {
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

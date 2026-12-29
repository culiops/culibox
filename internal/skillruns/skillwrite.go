package skillruns

// The one change CuliBox makes to a skill: its file is found again by the digest
// of its bytes and replaced whole. A box may write in some of these folders while
// this runs, so every name on the way may be a link, a pipe or another thing the
// next moment: what counts is what was opened, never an earlier look at a path.

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
)

var (
	// ErrSkillChanged says no file of the skill's name holds the bytes asked for.
	ErrSkillChanged = errors.New("skillruns: the skill's file is not the one that was read")
	// ErrSkillTwice says two files hold them: which one an agent loads is not known.
	ErrSkillTwice = errors.New("skillruns: two files of the skill hold the same bytes")
	// ErrSkillNotWritable says the skill is in a form that CuliBox does not write.
	ErrSkillNotWritable = errors.New("skillruns: the skill's file is not one that is written")
)

// errNotPlain is a name that is not the real folder or the plain file it has to be.
var errNotPlain = errors.New("skillruns: not a folder or a file of its own")

// SkillFile is a skill's file, found and held open for one Replace.
type SkillFile struct {
	Text  string // its bytes
	SHA   string // their SHA-256, in hex: Skill.FileSHA
	Place string // as Skill.Place

	base  string   // the folder it was reached from, its links resolved
	parts []string // from base to the skill's folder
	dir   *os.Root // the skill's folder, as it was opened
	mode  fs.FileMode
	info  fs.FileInfo // of the file
}

// Close lets the skill's folder go.
func (f *SkillFile) Close() error { return f.dir.Close() }

// skillPlace is a folder a skill's file may be in: parts, from base. base may be
// reached through a link, as the person set it up; each of parts must be a real
// folder.
type skillPlace struct {
	base  string
	parts []string
}

// FindSkill finds the file of the skill name whose digest is one of accept, in
// the project's skills folder and in the person's own (claudeWritePlaces).
//
// A file is written only when it is a regular file with one name, of at most
// maxLoadedBytes, without a byte-order mark or CRLF line ends; when the folders
// below the project's, the home or the account's are real ones; and when no box
// can write it (it is in no copy, no link a box can write leads out on the way,
// and the list of those folders could be read). Of such files only those with a
// digest of accept count, and one folder reached by two names holds one file.
// One that counts is returned; two are ErrSkillTwice. When none counts, the
// error is ErrSkillNotWritable if a place holds the name in a form that is
// refused and is not a link to one of the files judged here, and ErrSkillChanged
// else. A plugin's skill, or no skill's name, is ErrSkillNotWritable.
//
// On a disk that folds case (macOS) a Skill.md or a .Claude is found, as an
// agent there finds it, and Replace writes over that same file; how its name is
// spelled after that is the disk's matter.
//
// The caller closes what is returned.
func (c Collector) FindSkill(ctx context.Context, p Project, name string, accept []string) (*SkillFile, error) {
	if !safeSkill(name) || strings.Contains(name, ":") {
		return nil, ErrSkillNotWritable
	}
	r, err := c.newReading(ctx, p)
	if err != nil {
		return nil, err
	}
	r.deadline = r.until
	var (
		found *SkillFile
		twice bool
		plain []fs.FileInfo // every file in a form that is written
		odd   []string      // where one is that is not
	)
	for _, at := range r.claudeWritePlaces(p, name) {
		f, err := r.openSkill(at)
		switch {
		case errors.Is(err, fs.ErrNotExist):
		case err != nil:
			odd = append(odd, at.file())
		default:
			plain = append(plain, f.info)
			switch {
			case !slices.Contains(accept, f.SHA):
				f.Close()
			case found == nil:
				found = f
			default:
				twice = twice || !os.SameFile(found.info, f.info)
				f.Close()
			}
		}
	}
	switch {
	case ctx.Err() != nil:
		err = ctx.Err()
	case twice:
		err = ErrSkillTwice
	case found != nil:
		return found, nil
	case slices.ContainsFunc(odd, func(path string) bool { return !leadsToOneOf(path, plain) }):
		err = ErrSkillNotWritable
	default:
		err = ErrSkillChanged
	}
	if found != nil {
		found.Close()
	}
	return nil, err
}

// file is the skill's file at this place, as it is spelled.
func (at skillPlace) file() string {
	return filepath.Join(at.base, filepath.Join(at.parts...), claudeSkillFile)
}

// leadsToOneOf reports that path, its links followed, is one of files, as an
// account's link to the home's skills is. Nothing is read by it.
func leadsToOneOf(path string, files []fs.FileInfo) bool {
	fi, err := os.Stat(path)
	return err == nil && slices.ContainsFunc(files, func(o fs.FileInfo) bool { return os.SameFile(fi, o) })
}

// openSkill opens the skill's file at one place. fs.ErrNotExist says the place
// holds no file of that name; any other error that it holds one in a form that
// is not written.
func (r *reading) openSkill(at skillPlace) (*SkillFile, error) {
	// A link on the way to nothing is no skill that is refused.
	if _, err := os.Lstat(at.file()); absent(err) {
		return nil, fs.ErrNotExist
	}
	spelled := filepath.Clean(at.base)
	base := resolved(spelled)
	dirPath := filepath.Join(base, filepath.Join(at.parts...))
	// The links on the way to base are judged as for reading; below it there is
	// none. Without the list of what boxes can write, nothing is written.
	if _, ok := r.boxTurn(spelled, base); !ok || r.fence.unsure || r.fence.holds(filepath.Join(dirPath, claudeSkillFile)) {
		return nil, errNotPlain
	}
	dir, err := openFolder(base, at.parts)
	if err != nil {
		return nil, err
	}
	b, fi, err := readSkill(dir, claudeSkillFile)
	if err != nil {
		dir.Close()
		return nil, err
	}
	return &SkillFile{Text: string(b), SHA: fileSHA(b), Place: r.place(dirPath, false),
		base: base, parts: at.parts, dir: dir, mode: fi.Mode().Perm(), info: fi}, nil
}

// openFolder opens base, and below it each of parts as a real folder. The "/."
// opens a folder or nothing: a pipe put there is not waited on.
func openFolder(base string, parts []string) (*os.Root, error) {
	dir, err := os.OpenRoot(base + "/.")
	for _, part := range parts {
		if err != nil {
			break
		}
		parent := dir
		dir, err = openRealFolder(parent, part)
		parent.Close()
	}
	return dir, err
}

// openRealFolder opens the folder name of parent, and no link to one. os.Root
// follows a link that stays inside it, so what was opened is compared with what
// the name is now.
func openRealFolder(parent *os.Root, name string) (*os.Root, error) {
	dir, err := parent.OpenRoot(name + "/.")
	if err != nil {
		return nil, err
	}
	opened, err := dir.Stat(".")
	if err == nil {
		var named fs.FileInfo
		if named, err = parent.Lstat(name); err == nil && !os.SameFile(opened, named) {
			err = errNotPlain
		}
	}
	if err != nil {
		dir.Close()
		return nil, err
	}
	return dir, nil
}

// readSkill reads the file name of dir when it is one that is written. As in
// openRealFolder, a link is told by what was opened not being what has the name.
func readSkill(dir *os.Root, name string) ([]byte, fs.FileInfo, error) {
	f, err := dir.OpenFile(name, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, nil, err
	}
	defer f.Close()
	opened, err := f.Stat()
	if err != nil {
		return nil, nil, err
	}
	named, err := dir.Lstat(name)
	if err != nil {
		return nil, nil, err
	}
	if !opened.Mode().IsRegular() || !os.SameFile(opened, named) {
		return nil, nil, errNotPlain
	}
	// A rename would part a file with two names in two.
	if st, ok := opened.Sys().(*syscall.Stat_t); !ok || st.Nlink > 1 {
		return nil, nil, errNotPlain
	}
	b, err := io.ReadAll(io.LimitReader(f, maxLoadedBytes+1))
	if err != nil {
		return nil, nil, err
	}
	if !writtenAsShown(string(b)) {
		return nil, nil, errNotPlain
	}
	return b, opened, nil
}

// writtenAsShown reports a file's bytes that are written: not too long, and with
// nothing claudeNormal takes out, or the words shown would not be the bytes.
func writtenAsShown(s string) bool { return len(s) <= maxLoadedBytes && claudeNormal(s) == s }

// fileSHA is Skill.FileSHA of a file's bytes.
func fileSHA(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// renameSkill is os.Root's Rename; a test makes it fail.
var renameSkill = (*os.Root).Rename

// Replace puts text in the file's place, with the old mode, and returns its
// digest. It writes a new file beside it and renames it over the old one, so the
// old one stays whole when anything fails. It writes only when, just before the
// rename, the file is still byte for byte the one found, in the very folder that
// was found: else ErrSkillChanged. A save between that look and the rename is
// lost; no call closes this window. A text that could not be found again is
// ErrSkillNotWritable.
//
// f keeps what was found: find the file again for another Replace.
func (f *SkillFile) Replace(text string) (sha string, err error) {
	if !writtenAsShown(text) {
		return "", ErrSkillNotWritable
	}
	var random [8]byte
	if _, err := rand.Read(random[:]); err != nil {
		return "", notWritten(err)
	}
	tmp := "." + claudeSkillFile + ".culibox-" + hex.EncodeToString(random[:])
	out, err := f.dir.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return "", notWritten(err)
	}
	renamed := false
	defer func() {
		if !renamed {
			_ = f.dir.Remove(tmp)
		}
	}()
	_, err = out.WriteString(text)
	if err == nil {
		err = out.Chmod(f.mode) // not left to the umask
	}
	if err == nil {
		err = out.Sync()
	}
	if closed := out.Close(); err == nil {
		err = closed
	}
	if err != nil {
		return "", notWritten(err)
	}
	if !f.unchanged() {
		return "", ErrSkillChanged
	}
	if err := renameSkill(f.dir, tmp, claudeSkillFile); err != nil {
		return "", notWritten(err)
	}
	renamed = true
	// The new file is in place, so a folder that cannot be synced is no failure.
	if d, err := f.dir.Open("."); err == nil {
		_ = d.Sync()
		d.Close()
	}
	return fileSHA([]byte(text)), nil
}

// unchanged reports that the folder held is still the one at its place, and its
// file byte for byte the one found.
func (f *SkillFile) unchanged() bool {
	now, err := openFolder(f.base, f.parts)
	if err != nil {
		return false
	}
	defer now.Close()
	there, err := now.Stat(".")
	if err != nil {
		return false
	}
	if held, err := f.dir.Stat("."); err != nil || !os.SameFile(there, held) {
		return false
	}
	b, _, err := readSkill(f.dir, claudeSkillFile)
	return err == nil && fileSHA(b) == f.SHA
}

// notWritten says why a write failed, by the system's own word for it alone:
// the errors of package os name the path.
func notWritten(err error) error {
	var errno syscall.Errno
	if errors.As(err, &errno) {
		return fmt.Errorf("skillruns: the skill was not written: %w", errno)
	}
	return errors.New("skillruns: the skill was not written")
}

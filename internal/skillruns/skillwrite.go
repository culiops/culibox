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

// errBoxesUnread stops a search: without the list of what boxes can write, no
// place can be judged.
var errBoxesUnread = errors.New("skillruns: the list of folders a box can write could not be read")

// cannotRead is err as "could not be read", when it says nothing of what a file
// or a folder is: the system ran out of something, or the disk failed. ok is
// false for any other. The error holds no path.
func cannotRead(err error) (error, bool) {
	var errno syscall.Errno
	if errors.As(err, &errno) {
		switch errno {
		case syscall.EMFILE, syscall.ENFILE, syscall.ENOMEM, syscall.EIO, syscall.ESTALE, syscall.ETIMEDOUT, syscall.EINTR, syscall.EAGAIN:
			return fmt.Errorf("skillruns: the skill's file could not be read: %w", errno), true
		}
	}
	return nil, false
}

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
	whose   string // WhoseProject or WhosePerson
	account bool   // an agent account's, which is the person's too
	base    string
	parts   []string
}

// FindSkill finds the file of the skill name whose digest is one of accept, for
// the owner whose: WhoseProject looks in the project's skills folder,
// WhosePerson in the home's and in each account's (claudeWritePlaces). A file
// that a person's place leads to is the person's, by whatever name it is reached,
// as every project loads it: it is not given as the project's, so no skill is
// when the project's folder is the home.
//
// A file is written only when it is a regular file with one name that its owner
// may write, of at most maxLoadedBytes, without a byte-order mark or CRLF line
// ends, and when the folders below the project's, the home or the account's are
// real ones. Of boxes this is checked: the file is not in boxstate or in a copy
// a box works on, and a link that a box can write, on the way to the project's,
// the home or the account's folder, does not lead out of that box's reach. Not
// checked: a folder boxed in place is no copy. Its boxes are kept from the
// .claude directly in it, not from one further down.
//
// A file with a digest of accept counts at the places of both owners, and two
// different ones are ErrSkillTwice: which one an agent loads is not known. The
// one that counts is returned when it is whose. Otherwise the places of whose
// alone decide: ErrSkillNotWritable when one holds the name in a form that is
// refused (an account's link to a file judged in the home is none),
// ErrSkillChanged else. A plugin's skill, no skill's name or another whose is
// ErrSkillNotWritable.
//
// Any other error says nothing of the skill: the time for reading ran out, the
// caller left, or a list or a file could not be read.
//
// On a disk that folds case (macOS) a Skill.md or a .Claude is found, as an
// agent there finds it, and Replace writes over that same file; how its name is
// spelled after that is the disk's matter.
//
// The caller closes what is returned.
func (c Collector) FindSkill(ctx context.Context, p Project, name, whose string, accept []string) (*SkillFile, error) {
	if !safeSkill(name) || strings.Contains(name, ":") || whose != WhoseProject && whose != WhosePerson {
		return nil, ErrSkillNotWritable
	}
	r, err := c.newReading(ctx, p)
	if err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if r.fence.unsure {
		return nil, errBoxesUnread
	}
	r.deadline = r.until
	places := r.claudeWritePlaces(p, name)
	var persons []fs.FileInfo // what the person's places lead to
	for _, at := range places {
		if at.whose == WhosePerson {
			if fi, err := os.Stat(at.file()); err == nil {
				persons = append(persons, fi)
			}
		}
	}
	var (
		found  *SkillFile
		first  fs.FileInfo // of the first file with a digest of accept
		twice  bool
		unread error
		plain  []fs.FileInfo // the person's files in a form that is written
		odd    []skillPlace  // the places of whose that are refused
	)
	for _, at := range places {
		if r.late() {
			break
		}
		f, err := r.openSkill(at)
		if err != nil {
			if cannot, ok := cannotRead(err); ok {
				unread = cannot
			} else if !errors.Is(err, fs.ErrNotExist) && at.whose == whose {
				odd = append(odd, at)
			}
			continue
		}
		owner := at.whose
		if isOneOf(f.info, persons) {
			owner = WhosePerson
		}
		if at.whose == WhosePerson {
			plain = append(plain, f.info)
		} else if owner != at.whose && whose == at.whose {
			odd = append(odd, at) // reached as the project's, but the person's
		}
		accepted := slices.Contains(accept, f.SHA)
		if accepted && first == nil {
			first = f.info
		} else if accepted {
			twice = twice || !os.SameFile(first, f.info)
		}
		if accepted && found == nil && at.whose == whose && owner == whose {
			found = f
		} else {
			f.Close()
		}
	}
	switch {
	case ctx.Err() != nil:
		err = ctx.Err()
	case r.gaps.late: // a place may have been judged wrong, or not at all
		err = errLate
	case unread != nil: // and may hold a second file
		err = unread
	case twice:
		err = ErrSkillTwice
	case found != nil:
		return found, nil
	case slices.ContainsFunc(odd, func(at skillPlace) bool { return !at.account || !leadsToOneOf(at.file(), plain) }):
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

// isOneOf reports that fi is of one of files.
func isOneOf(fi fs.FileInfo, files []fs.FileInfo) bool {
	return slices.ContainsFunc(files, func(o fs.FileInfo) bool { return os.SameFile(fi, o) })
}

// leadsToOneOf reports that path, its links followed, is one of files, as an
// account's link to the home's skills is. Nothing is read by it. It is asked of
// an account's place alone, whose links are CuliBox's.
func leadsToOneOf(path string, files []fs.FileInfo) bool {
	fi, err := os.Stat(path)
	return err == nil && isOneOf(fi, files)
}

// openSkill opens the skill's file at one place. fs.ErrNotExist says the place
// holds no file of that name; an error that cannotRead knows, that it could not
// be told; any other, that it holds one in a form that is not written.
func (r *reading) openSkill(at skillPlace) (*SkillFile, error) {
	// A link on the way to nothing is no skill that is refused.
	if _, err := os.Lstat(at.file()); absent(err) {
		return nil, fs.ErrNotExist
	}
	base, dir, err := r.openPlace(at)
	if err != nil {
		return nil, err
	}
	b, fi, err := readSkill(dir, claudeSkillFile)
	if err != nil {
		dir.Close()
		return nil, err
	}
	return &SkillFile{Text: string(b), SHA: fileSHA(b), Place: r.place(filepath.Join(base, filepath.Join(at.parts...)), false),
		base: base, parts: at.parts, dir: dir, mode: fi.Mode().Perm(), info: fi}, nil
}

// openPlace opens the skill's folder at a place, and says the base it was reached
// from, links resolved. It is judged and opened twice, and both times must give
// one folder: a box that can write above the base could put a link there between
// the look and the open. One that is put and taken away several times, between
// the very steps of these looks, is not seen.
func (r *reading) openPlace(at skillPlace) (base string, dir *os.Root, err error) {
	open := func() (string, *os.Root, error) {
		spelled := filepath.Clean(at.base)
		base := resolved(spelled)
		file := filepath.Join(base, filepath.Join(at.parts...), claudeSkillFile)
		// The links on the way to base are judged as for reading; below it there
		// is none.
		if _, ok := r.boxTurn(spelled, base); !ok || r.fence.holds(file) {
			return "", nil, errNotPlain
		}
		dir, err := openFolder(base, at.parts)
		return base, dir, err
	}
	base, dir, err = open()
	if err != nil {
		return "", nil, err
	}
	_, again, err := open()
	if err == nil {
		err = sameFolder(dir, again)
		again.Close()
	}
	if err != nil {
		dir.Close()
		return "", nil, err
	}
	return base, dir, nil
}

// sameFolder is nil when a and b are one folder.
func sameFolder(a, b *os.Root) error {
	x, err := a.Stat(".")
	if err != nil {
		return err
	}
	y, err := b.Stat(".")
	if err != nil {
		return err
	}
	if !os.SameFile(x, y) {
		return errNotPlain
	}
	return nil
}

// The opens a test steps into: os.OpenRoot and os.Root's OpenFile.
var (
	openBase      = os.OpenRoot
	openSkillFile = (*os.Root).OpenFile
)

// openFolder opens base, and below it each of parts as a real folder. The "/."
// opens a folder or nothing: a pipe put there is not waited on.
func openFolder(base string, parts []string) (*os.Root, error) {
	dir, err := openBase(base + "/.")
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
	f, err := openSkillFile(dir, name, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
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
	// A file its owner may not write was protected, and a rename would replace it
	// all the same.
	if opened.Mode().Perm()&0o200 == 0 {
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
// was found (else ErrSkillChanged, or another error when that could not be read),
// and the new file still has its name. A text that could not be found again is
// ErrSkillNotWritable.
//
// No call closes the window from these looks to the rename: a save in it is lost,
// and what can write the folder can change the new file or put another under its
// name, as it can write the skill itself.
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
	// Held open to the end, so that no other file is given its number meanwhile.
	defer func() {
		out.Close()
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
	var written fs.FileInfo
	if err == nil {
		written, err = out.Stat()
	}
	if err != nil {
		return "", notWritten(err)
	}
	if err := f.unchanged(); err != nil {
		return "", err
	}
	if now, err := f.dir.Lstat(tmp); err != nil || !os.SameFile(now, written) {
		return "", errors.New("skillruns: the skill was not written: the new file was moved before it was in place")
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

// unchanged is nil when the folder held is still the one at its place, and its
// file byte for byte the one found; ErrSkillChanged when it is not.
func (f *SkillFile) unchanged() error {
	now, err := openFolder(f.base, f.parts)
	if err == nil {
		err = sameFolder(now, f.dir)
		now.Close()
	}
	var b []byte
	if err == nil {
		b, _, err = readSkill(f.dir, claudeSkillFile)
	}
	if cannot, ok := cannotRead(err); ok {
		return cannot
	}
	if err != nil || fileSHA(b) != f.SHA {
		return ErrSkillChanged
	}
	return nil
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

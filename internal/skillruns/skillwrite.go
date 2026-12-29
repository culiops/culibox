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

	"golang.org/x/sys/unix"
)

var (
	// ErrSkillChanged says no file of the skill's name holds the bytes asked for.
	ErrSkillChanged = errors.New("skillruns: the skill's file is not the one that was read")
	// ErrSkillTwice says two files hold them: which one an agent loads is not known.
	ErrSkillTwice = errors.New("skillruns: two files of the skill hold the same bytes")
	// ErrSkillNotWritable says the skill is in a form that CuliBox does not write.
	ErrSkillNotWritable = errors.New("skillruns: the skill's file is not one that is written")
	// ErrSkillReadOnly is the ErrSkillNotWritable of a file, or a folder, that may not be written.
	ErrSkillReadOnly = fmt.Errorf("%w: it, or its folder, is read only", ErrSkillNotWritable)
	// ErrSkillTooLong is the ErrSkillNotWritable of new words with which the file would be longer than is written.
	ErrSkillTooLong = fmt.Errorf("%w: the new text is too long", ErrSkillNotWritable)
)

// errNotPlain is a name that is not the real folder or the plain file it has to be.
var errNotPlain = errors.New("skillruns: not a folder or a file of its own")

// errReadOnly is a file that its owner may not write.
var errReadOnly = fmt.Errorf("%w: read only", errNotPlain)

// errBoxesUnread and errAccountsUnlisted stop a search: without the list of
// what boxes can write no place can be judged, and without the accounts it is not
// known whose a file is, nor whether there is a second one. errUntold is a place
// that could not be judged.
var (
	errBoxesUnread      = errors.New("skillruns: the list of folders a box can write could not be read")
	errAccountsUnlisted = errors.New("skillruns: the agent accounts could not be listed")
	errUntold           = errors.New("skillruns: whether a box can write the skill could not be told")
)

// cannotRead is err as "could not be read". ok is false when err says what is
// there: nothing, or another thing than the folder or the file it has to be.
// Whatever else it is says nothing of the skill.
func cannotRead(err error) (error, bool) {
	// ENXIO is how a socket or a device answers an open.
	for _, says := range []error{fs.ErrNotExist, errNotPlain, syscall.ELOOP, syscall.ENOTDIR, syscall.ENXIO} {
		if err == nil || errors.Is(err, says) {
			return nil, false
		}
	}
	if errors.Is(err, errUntold) {
		return errUntold, true // it was not the file
	}
	return unreadable(err), true
}

// unreadable is err without the path it may name.
func unreadable(err error) error {
	var errno syscall.Errno
	if errors.As(err, &errno) {
		return fmt.Errorf("skillruns: the skill's file could not be read: %w", errno)
	}
	return errors.New("skillruns: the skill's file could not be read")
}

// SkillFile is a skill's file, found and held open for one Replace.
type SkillFile struct {
	Text  string // its bytes
	SHA   string // their SHA-256, in hex: Skill.FileSHA
	Place string // as Skill.Place
	// PathSHA is the SHA-256, in hex, of the path of the file, the links to the base resolved: two files can have the
	// same Place.
	PathSHA string

	base   string      // the folder it was reached from, its links resolved
	parts  []string    // from base to the skill's folder
	dir    *os.Root    // the skill's folder, as it was opened
	folder fs.FileInfo // of dir
	mode   fs.FileMode
	// readOnly says that we may not write in the folder, so no Replace would be taken.
	readOnly bool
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
// WhosePerson in the home's and in each account's (claudeWritePlaces). A skill
// in a folder that a person's place leads to is the person's, by whatever name it
// is reached, as every project loads it: it is not given as the project's, so no
// skill is when the project's folder is the home.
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
// refused (an account's link into a folder judged in the home is none),
// ErrSkillChanged else. A plugin's skill, no skill's name or another whose is
// ErrSkillNotWritable. A file its owner may not write, and one that counts in a
// folder we may not write, is ErrSkillReadOnly.
//
// Any other error says nothing of the skill: the time for reading ran out, the
// caller left, or something could not be read: the list of box folders or of
// agent accounts, what tells whether a box can write a place, or a file.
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
	if r.accountsUnlisted {
		return nil, errAccountsUnlisted
	}
	r.deadline = r.until
	places := r.claudeWritePlaces(p, name)
	type refused struct {
		at  skillPlace
		why error
	}
	var (
		found     *SkillFile
		first     fs.FileInfo // the folder of the first file with a digest of accept
		twice     bool
		unread    error
		plain     []fs.FileInfo // the folders of the person's files in a form that is written
		project   fs.FileInfo   // the folder of the project's, when it is in such a form
		projectAt skillPlace
		odd       []refused // the places of whose that are refused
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
				why := ErrSkillNotWritable
				if errors.Is(err, errReadOnly) {
					why = ErrSkillReadOnly
				}
				odd = append(odd, refused{at, why})
			}
			continue
		}
		if at.whose == WhosePerson {
			plain = append(plain, f.folder)
		} else {
			project, projectAt = f.folder, at
		}
		if slices.Contains(accept, f.SHA) {
			if first == nil {
				first = f.folder
			} else if !os.SameFile(first, f.folder) {
				twice = true
			}
			if found == nil && at.whose == whose {
				found = f
				continue
			}
		}
		f.Close()
	}
	// Asked when every file is open, and of folders, which a save by rename keeps.
	persons, err := ledTo(places)
	if err != nil {
		unread = err
	}
	if whose == WhoseProject && project != nil && isOneOf(project, persons) {
		odd = append(odd, refused{projectAt, ErrSkillNotWritable}) // reached as the project's, but the person's
		if found != nil {
			found.Close()
			found = nil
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
	case found != nil && found.readOnly:
		err = ErrSkillReadOnly
	case found != nil:
		return found, nil
	default:
		err = ErrSkillChanged
		refuses := func(o refused) bool { return !o.at.account || !leadsToOneOf(o.at.file(), plain) }
		if i := slices.IndexFunc(odd, refuses); i >= 0 {
			err = odd[i].why
		}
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

// folderLedTo is the folder that the file at path really is in, its links
// followed. Nothing is read.
func folderLedTo(path string) (fs.FileInfo, error) {
	real, err := filepath.EvalSymlinks(path)
	if err != nil {
		return nil, err
	}
	return os.Stat(filepath.Dir(real))
}

// ledTo is the folders that the person's places lead to. A place that leads
// nowhere is passed over; one that cannot be followed is an error, as it may lead
// to the project's skill.
func ledTo(places []skillPlace) (folders []fs.FileInfo, err error) {
	for _, at := range places {
		if at.whose != WhosePerson {
			continue
		}
		switch fi, err := folderLedTo(at.file()); {
		case err == nil:
			folders = append(folders, fi)
		case !absent(err):
			return folders, unreadable(err)
		}
	}
	return folders, nil
}

// leadsToOneOf reports that path leads into one of folders, as an account's link
// to the home's skills does. It is asked of an account's place alone, whose links
// are CuliBox's.
func leadsToOneOf(path string, folders []fs.FileInfo) bool {
	fi, err := folderLedTo(path)
	return err == nil && isOneOf(fi, folders)
}

// openSkill opens the skill's file at one place. fs.ErrNotExist says the place
// holds no file of that name; an error that cannotRead takes, that it could not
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
	var folder fs.FileInfo
	if err == nil {
		folder, err = dir.Stat(".")
	}
	var writable bool
	if err == nil {
		writable, err = mayWrite(dir)
	}
	if err != nil {
		dir.Close()
		return nil, err
	}
	folderPath := filepath.Join(base, filepath.Join(at.parts...))
	return &SkillFile{Text: string(b), SHA: fileSHA(b), Place: r.place(folderPath, false),
		PathSHA: fileSHA([]byte(filepath.Join(folderPath, claudeSkillFile))),
		base:    base, parts: at.parts, dir: dir, folder: folder, mode: fi.Mode().Perm(), readOnly: !writable}, nil
}

// mayWrite asks the system whether we may write in dir, as a Replace must: the mode says nothing of a mount that is
// read only, nor of whose the folder is.
func mayWrite(dir *os.Root) (bool, error) {
	f, err := dir.Open(".")
	if err != nil {
		return false, err
	}
	defer f.Close()
	err = unix.Faccessat(int(f.Fd()), ".", unix.W_OK, 0)
	if errors.Is(err, unix.EACCES) || errors.Is(err, unix.EPERM) || errors.Is(err, unix.EROFS) {
		return false, nil
	}
	return err == nil, err
}

// openPlace opens the skill's folder at a place, and says the base it was reached
// from, links resolved. It is judged and opened twice, and both times must give
// one folder: a box that can write above the base could put a link there between
// the look and the open. One that is put and taken away several times, between
// the very steps of these looks, is not seen.
func (r *reading) openPlace(at skillPlace) (base string, dir *os.Root, err error) {
	open := func() (string, *os.Root, error) {
		spelled := filepath.Clean(at.base)
		base, err := filepath.EvalSymlinks(spelled)
		if err != nil {
			return "", nil, err
		}
		if r.fence.holds(filepath.Join(base, filepath.Join(at.parts...), claudeSkillFile)) {
			return "", nil, errNotPlain
		}
		// The links on the way to base are judged as for reading; below it there
		// is none.
		r.untold = false
		if _, ok := r.boxTurn(spelled, base); !ok {
			if r.untold {
				return "", nil, errUntold
			}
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
		// A link that leads out of parent is refused with an error of no errno.
		if named, e := parent.Lstat(name); e == nil && !named.IsDir() {
			return nil, errNotPlain
		}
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
		// As in openRealFolder; a socket or a device is told by its name too.
		if named, e := dir.Lstat(name); e == nil && !named.Mode().IsRegular() {
			return nil, nil, errNotPlain
		}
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
		return nil, nil, errReadOnly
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

// renameSkill and lstatTemp are os.Root's Rename and Lstat; a test makes them fail.
var (
	renameSkill = (*os.Root).Rename
	lstatTemp   = (*os.Root).Lstat
)

// Writes reports whether text would be written in the file's place, as Replace asks it, and writes nothing.
func (f *SkillFile) Writes(text string) error {
	switch {
	case len(text) > maxLoadedBytes:
		return ErrSkillTooLong
	case !writtenAsShown(text):
		return ErrSkillNotWritable
	}
	return nil
}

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
	if err := f.Writes(text); err != nil {
		return "", err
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
	switch now, err := lstatTemp(f.dir, tmp); {
	case absent(err), err == nil && !os.SameFile(now, written):
		return "", errors.New("skillruns: the skill was not written: the new file was moved before it was in place")
	case err != nil:
		return "", notWritten(err)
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

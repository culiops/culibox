package library

import (
	"errors"
	"fmt"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"unicode"
	"unicode/utf8"

	"github.com/culiops/culibox/internal/box"
	"github.com/culiops/culibox/internal/config"
)

// The codes of a refused folder (FolderVerdict.Code).
const (
	FolderPath     = "path"     // not a full, clean path
	FolderFile     = "file"     // a file, not a folder
	FolderGone     = "gone"     // nothing is there
	FolderWritable = "writable" // a box can write there; Reason says how it lies to which place
	FolderUnsafe   = "unsafe"   // every other rule
)

// maxFolderDirect is how many entries a folder may hold directly.
const maxFolderDirect = 1000

// One plain reason per rule, for "CuliBox cannot use this folder: <reason>.".
const (
	reasonFolderGone      = "there is no folder at this path"
	reasonFolderLink      = "a part of its path is a link"
	reasonFolderHome      = "it is your home folder"
	reasonFolderHoldsHome = "it holds your home folder"
	reasonFolderSystem    = "it is a system folder or one boxes use for themselves"
	reasonFolderOwn       = "it is part of CuliBox's own folders"
	reasonFolderIPC       = "it holds a socket or a named pipe"
	reasonFolderTooLarge  = "it is too large to check"
	reasonFolderHardLink  = "a file in it also has another name on this computer (a hard link)"
	reasonFolderMount     = "another disk or folder is mounted inside it"
	reasonFolderOthers    = "other users of this computer can change it"
	reasonFolderChar      = "its path has a character CuliBox cannot pass to a box"

	// Draft, mine: not in the plan's Words table yet.
	reasonFolderUnreadable = "CuliBox cannot read everything in it"
	reasonFolderUnsure     = "CuliBox cannot check whether it overlaps %s"        // a place
	reasonFolderLinkInto   = "%s in it is a link into %s, which a box can change" // a name, a place
	reasonFolderLinkLost   = "CuliBox cannot tell where the link %s in it leads"  // a name
)

var reasonFolderTooMany = fmt.Sprintf("it holds more than %d files", maxFolderDirect)

// folderDiskReasons words a refusal of FolderEnv.Disk. Not listed: PathGone and
// PathNotFolder, which have the code FolderGone.
var folderDiskReasons = map[box.PathRefusal]string{
	box.PathLink:        reasonFolderLink,
	box.PathBadChar:     reasonFolderChar,
	box.PathHome:        reasonFolderHome,
	box.PathHoldsHome:   reasonFolderHoldsHome,
	box.PathHostSecrets: reasonFolderSystem,
	box.PathProtected:   reasonFolderOwn,
	box.PathIPC:         reasonFolderIPC,
	box.PathUnreadable:  reasonFolderUnreadable,
	box.PathTooLarge:    reasonFolderTooLarge,
}

// CheckFolder decides whether boxes may use the folder p of the user's own
// programs. An empty Code is a pass, and ID is then the folder that was
// checked (nil on macOS). A refusal carries its code and plain reason and
// nothing else. An error means the check could not be made: the caller must not
// use the folder then either. Its text is for the log, what came from the disk
// quoted.
func CheckFolder(env FolderEnv, p string) (FolderVerdict, error) {
	if env.Disk == nil || env.Shared == nil || env.Writable == nil {
		return FolderVerdict{}, errors.New("library: the checks of a " + box.ToolFolderKind + " are not set up")
	}
	if err := config.CheckToolFolderShape(p); err != nil {
		code, reason := folderShapeReason(p)
		return folderRefused(p, code, reason, err)
	}
	fi, err := os.Lstat(p)
	switch {
	case errors.Is(err, fs.ErrNotExist), errors.Is(err, syscall.ENOTDIR): // the second: below a file
		return folderRefused(p, FolderGone, reasonFolderGone, err)
	case err == nil && fi.Mode().IsRegular():
		// Disk takes a file, because a readable path may be one.
		return folderRefused(p, FolderFile, reasonFolderGone, errors.New("a regular file"))
	}
	id, err := env.Disk(p)
	if err != nil {
		why := box.ContextPathRefusal(err)
		if why == box.PathGone || why == box.PathNotFolder {
			return folderRefused(p, FolderGone, reasonFolderGone, err)
		}
		if reason := folderDiskReasons[why]; reason != "" {
			return folderRefused(p, FolderUnsafe, reason, err)
		}
		return folderNotChecked(p, err)
	}

	mounts, err := readHostMounts()
	if err != nil {
		return folderNotChecked(p, err)
	}
	scan, err := box.ScanToolFolder(p, mounts)
	switch {
	case errors.Is(err, box.ErrToolFolderTooLarge):
		return folderRefused(p, FolderUnsafe, reasonFolderTooLarge, err)
	case errors.Is(err, box.ErrToolFolderUnreadable):
		return folderRefused(p, FolderUnsafe, reasonFolderUnreadable, err)
	case err != nil:
		return folderNotChecked(p, err)
	case scan.Direct > maxFolderDirect:
		return folderRefused(p, FolderUnsafe, reasonFolderTooMany, fmt.Errorf("%d entries", scan.Direct))
	case scan.HardLink != "":
		return folderRefused(p, FolderUnsafe, reasonFolderHardLink, errors.New(scan.HardLink))
	case scan.MountPoint != "":
		return folderRefused(p, FolderUnsafe, reasonFolderMount, errors.New(scan.MountPoint))
	case scan.IPC != "":
		return folderRefused(p, FolderUnsafe, reasonFolderIPC, errors.New(scan.IPC))
	}

	ents, err := os.ReadDir(p)
	if err != nil {
		return folderRefused(p, FolderUnsafe, reasonFolderUnreadable, err)
	}
	open, err := othersCanChange(p, ents)
	if err != nil {
		return folderRefused(p, FolderUnsafe, reasonFolderUnreadable, err)
	}
	if open != "" {
		return folderRefused(p, FolderUnsafe, reasonFolderOthers, fmt.Errorf("every user can write %s", open))
	}

	places := env.Writable()
	if len(places) == 0 {
		// There is always one, CuliBox's data folder, so the list is broken.
		return folderNotChecked(p, errors.New("the list of places a box can write is empty"))
	}
	o, err := findOverlap(p, places, mounts, foldPaths)
	switch {
	case err != nil:
		return folderNotChecked(p, err)
	case o.how != "":
		reason := o.how + " " + o.place.words()
		return folderRefused(p, FolderWritable, reason, errors.New(reason))
	case o.unsure != "":
		return folderRefused(p, FolderUnsafe, fmt.Sprintf(reasonFolderUnsure, o.place.words()), errors.New(o.unsure))
	}

	finder, err := newPlaceFinder(places, mounts, foldPaths)
	if err != nil {
		return folderNotChecked(p, err)
	}
	for _, e := range ents {
		if e.Type()&fs.ModeSymlink == 0 {
			continue
		}
		pl, unsure, err := finder.linkInto(filepath.Join(p, e.Name()))
		switch {
		case err != nil:
			return folderNotChecked(p, err)
		case unsure != nil:
			return folderRefused(p, FolderUnsafe, fmt.Sprintf(reasonFolderLinkLost, shownLinkName(e.Name())), unsure)
		case pl != nil:
			reason := fmt.Sprintf(reasonFolderLinkInto, shownLinkName(e.Name()), pl.words())
			return folderRefused(p, FolderUnsafe, reason, errors.New(reason))
		}
	}

	v := FolderVerdict{ID: id}
	if err := env.Shared(p); err != nil && !errors.As(err, &v.NotShared) {
		return folderNotChecked(p, err)
	}
	return v, nil
}

// folderNotChecked is the answer when the check of p could not be made.
func folderNotChecked(p string, err error) (FolderVerdict, error) {
	return FolderVerdict{}, fmt.Errorf("library: %s %q: %w", box.ToolFolderKind, p, quotedError{err})
}

// quotedError is err with its text quoted: it can hold the name of a file in
// the folder.
type quotedError struct{ err error }

func (e quotedError) Error() string { return strconv.Quote(e.err.Error()) }
func (e quotedError) Unwrap() error { return e.err }

// folderRefused is the verdict of a refusal. why is for the log only, quoted:
// it can hold the name of a file in the folder.
func folderRefused(p, code, reason string, why error) (FolderVerdict, error) {
	log.Printf("library: %s %q refused (%s): %q", box.ToolFolderKind, p, code, why)
	return FolderVerdict{Code: code, Reason: reason}, nil
}

// folderShapeReason is the code and reason of a path CheckToolFolderShape
// refused.
func folderShapeReason(p string) (code, reason string) {
	switch {
	case !filepath.IsAbs(p):
		return FolderPath, reasonFolderGone
	case strings.Contains(p, ":"), box.MountUnsafe(p) != "":
		return FolderUnsafe, reasonFolderChar
	case filepath.Clean(p) != p:
		return FolderPath, reasonFolderGone
	}
	return FolderUnsafe, reasonFolderSystem
}

// othersCanChange returns a path through which any user of this machine can
// change the programs of the folder p, or "": the folder or a regular file
// directly in it that every user can write; or a parent of it, or a folder
// directly in it, that every user can write and that has no sticky bit, so that
// they can swap what is there (/tmp has the bit). ents is what is directly in
// p, and p has no symlink in it.
func othersCanChange(p string, ents []os.DirEntry) (string, error) {
	const others = 0o002
	fi, err := os.Lstat(p)
	if err != nil {
		return "", err
	}
	if fi.Mode()&others != 0 {
		return p, nil
	}
	for dir := filepath.Dir(p); ; dir = filepath.Dir(dir) {
		fi, err := os.Lstat(dir)
		if err != nil {
			return "", err
		}
		if fi.Mode()&others != 0 && fi.Mode()&fs.ModeSticky == 0 {
			return dir, nil
		}
		if dir == filepath.Dir(dir) {
			break
		}
	}
	for _, e := range ents {
		if !e.Type().IsRegular() && !e.IsDir() {
			continue // a link's own mode says nothing
		}
		fi, err := e.Info()
		if errors.Is(err, fs.ErrNotExist) {
			continue // deleted since the folder was listed
		}
		if err != nil {
			return "", err
		}
		if fi.Mode()&others != 0 && !(fi.IsDir() && fi.Mode()&fs.ModeSticky != 0) {
			return filepath.Join(p, e.Name()), nil
		}
	}
	return "", nil
}

// words is the place in the refusal of a folder a box can write.
func (pl WritablePlace) words() string {
	switch pl.What {
	case "copy":
		return "a private copy of a repository (" + pl.Path + ")"
	case "data":
		return "CuliBox's data folder (" + pl.Path + ")"
	}
	return "the folder a box works in (" + pl.Path + ")"
}

// shownLinkName is a file name from the folder as the screen may show it: a
// character that does not print and a byte that is no UTF-8 are written as \xNN
// for each byte, and the whole is cut at 120 characters, never inside one of
// those.
func shownLinkName(s string) string {
	const most = 120
	var b strings.Builder
	n := 0
	for i := 0; i < len(s); {
		r, size := utf8.DecodeRuneInString(s[i:])
		piece, width := s[i:i+size], 1
		if !unicode.IsPrint(r) || (r == utf8.RuneError && size == 1) {
			piece = ""
			for _, c := range []byte(s[i : i+size]) {
				piece += fmt.Sprintf(`\x%02x`, c)
			}
			width = len(piece)
		}
		if n+width > most {
			break
		}
		b.WriteString(piece)
		n += width
		i += size
	}
	return b.String()
}

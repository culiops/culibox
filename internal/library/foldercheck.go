package library

import (
	"errors"
	"fmt"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"strings"
	"syscall"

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
	box.PathTooLarge:    reasonFolderTooLarge,
}

// CheckFolder decides whether boxes may use the folder p of the user's own
// programs. An empty Code is a pass, and ID is then the folder that was
// checked (nil on macOS). A refusal carries its code and plain reason and
// nothing else. An error means the check could not be made, a folder CuliBox
// cannot read included: the caller must not use the folder then either.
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
		why := box.ContextPathRefusal(p, err)
		if why == box.PathGone || why == box.PathNotFolder {
			return folderRefused(p, FolderGone, reasonFolderGone, err)
		}
		if reason := folderDiskReasons[why]; reason != "" {
			return folderRefused(p, FolderUnsafe, reason, err)
		}
		return FolderVerdict{}, fmt.Errorf("library: %w", err)
	}

	scan, err := box.ScanToolFolder(p)
	switch {
	case errors.Is(err, box.ErrToolFolderTooLarge):
		return folderRefused(p, FolderUnsafe, reasonFolderTooLarge, err)
	case err != nil:
		return FolderVerdict{}, fmt.Errorf("library: %w", err)
	case scan.Direct > maxFolderDirect:
		return folderRefused(p, FolderUnsafe, reasonFolderTooMany, fmt.Errorf("%d entries", scan.Direct))
	case scan.HardLink != "":
		return folderRefused(p, FolderUnsafe, reasonFolderHardLink, errors.New(scan.HardLink))
	case scan.MountPoint != "":
		return folderRefused(p, FolderUnsafe, reasonFolderMount, errors.New(scan.MountPoint))
	case scan.IPC != "":
		return folderRefused(p, FolderUnsafe, reasonFolderIPC, errors.New(scan.IPC))
	}

	open, err := othersCanChange(p)
	if err != nil {
		return FolderVerdict{}, fmt.Errorf("library: %s %s: %w", box.ToolFolderKind, p, err)
	}
	if open != "" {
		return folderRefused(p, FolderUnsafe, reasonFolderOthers, fmt.Errorf("every user can write %s", open))
	}

	if pl, how := findOverlap(p, env.Writable(), foldPaths); how != "" {
		reason := how + " " + pl.words()
		return folderRefused(p, FolderWritable, reason, errors.New(reason))
	}

	v := FolderVerdict{ID: id}
	if err := env.Shared(p); err != nil && !errors.As(err, &v.NotShared) {
		return FolderVerdict{}, fmt.Errorf("library: %s %s: %w", box.ToolFolderKind, p, err)
	}
	return v, nil
}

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
// directly in it that every user can write, or a parent of it that every user
// can write and that has no sticky bit, so that they can put another folder in
// its place (/tmp has the bit). p has no symlink in it.
func othersCanChange(p string) (string, error) {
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
	ents, err := os.ReadDir(p)
	if err != nil {
		return "", err
	}
	for _, e := range ents {
		if !e.Type().IsRegular() {
			continue // a link's own mode says nothing
		}
		fi, err := e.Info()
		if errors.Is(err, fs.ErrNotExist) {
			continue // deleted since the folder was listed
		}
		if err != nil {
			return "", err
		}
		if fi.Mode()&others != 0 {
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

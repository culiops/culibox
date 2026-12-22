package box

import (
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"
	"strings"
	"syscall"
)

// What a library folder of programs is checked for beyond a context path: a
// file or folder in it that is changed through another path, and its size.

// ToolScan is what ScanToolFolder found. A path in it is the first one of its
// kind, in walk order, or "".
type ToolScan struct {
	Entries int // everything seen, the folder itself included
	Direct  int // entries directly in the folder
	// HardLink is a regular file with more than one name: a write through the
	// other name changes the program.
	HardLink string
	// MountPoint is a folder on another device. What is in it is not scanned.
	MountPoint string
	IPC        string // a unix socket or named pipe
}

// ErrToolFolderTooLarge marks a folder with more entries than a scan reads.
var ErrToolFolderTooLarge = errors.New("too large to scan")

// ScanToolFolder walks the folder p once, no symlink followed, over at most
// socketScanMaxEntries entries. It fails closed: a tree over the limit and a
// folder it cannot read are errors, because either could hide what it looks
// for, and an error comes with no result.
//
// Only a folder's device is compared: on an overlay file system the files of
// one plain folder can be on another device than the folder.
func ScanToolFolder(p string) (ToolScan, error) {
	var scan ToolScan
	var top *syscall.Stat_t
	err := filepath.WalkDir(p, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if scan.Entries >= socketScanMaxEntries {
			return fmt.Errorf("%w (over %d entries)", ErrToolFolderTooLarge, socketScanMaxEntries)
		}
		scan.Entries++
		if path != p && filepath.Dir(path) == p {
			scan.Direct++
		}
		fi, err := d.Info()
		if errors.Is(err, fs.ErrNotExist) && path != p && !d.IsDir() {
			return nil // deleted since its folder was listed: an editor's temporary file
		}
		if err != nil {
			return err
		}
		st, ok := fi.Sys().(*syscall.Stat_t)
		if !ok {
			return fmt.Errorf("%s: its links and device cannot be read", path)
		}
		if path == p {
			if !fi.IsDir() {
				return errors.New("not a folder")
			}
			top = st
		}
		switch {
		case fi.IsDir() && st.Dev != top.Dev:
			if scan.MountPoint == "" {
				scan.MountPoint = path
			}
			return fs.SkipDir
		case fi.Mode().IsRegular() && st.Nlink > 1 && scan.HardLink == "":
			scan.HardLink = path
		case fi.Mode()&(fs.ModeSocket|fs.ModeNamedPipe) != 0 && scan.IPC == "":
			scan.IPC = path
		}
		return nil
	})
	if err != nil {
		return ToolScan{}, fmt.Errorf("%s %s: %w", ToolFolderKind, p, err)
	}
	return scan, nil
}

// PathRefusal names the rule CheckContextPathID refused a path by, for a caller
// that words the refusal itself. "" is a refusal with no rule of its own: the
// path could not be read, or it changed during the check.
type PathRefusal string

const (
	PathGone        PathRefusal = "gone"         // nothing is there
	PathNotFolder   PathRefusal = "not_folder"   // neither a folder nor a regular file
	PathLink        PathRefusal = "link"         // a component is a symlink
	PathBadChar     PathRefusal = "bad_char"     // MountUnsafe
	PathHome        PathRefusal = "home"         // the home folder
	PathHoldsHome   PathRefusal = "holds_home"   // a parent of it
	PathHostSecrets PathRefusal = "host_secrets" // at or in one of hostSocketDirs
	PathProtected   PathRefusal = "protected"    // overlaps a ProtectedDir
	PathIPC         PathRefusal = "ipc"          // holds a socket or a named pipe
	PathTooLarge    PathRefusal = "too_large"    // too many entries to scan
)

// ContextPathRefusal is the rule behind err, the answer of CheckContextPathID
// for p. The refusal carries only its text, so the text is what is read, from
// its fixed start: the free parts (a path, a system error) come after it.
// TestContextPathRefusal holds the two together.
func ContextPathRefusal(p string, err error) PathRefusal {
	var refused *ctxPathError
	if !errors.As(err, &refused) {
		return ""
	}
	why, ok := strings.CutPrefix(refused.msg, "context_paths "+p+": ")
	if !ok {
		return ""
	}
	starts := func(s string) bool { return strings.HasPrefix(why, s) }
	switch {
	case why == "does not exist":
		return PathGone
	case starts("must be a directory or a regular file"):
		return PathNotFolder
	case starts("/") && strings.HasSuffix(why, " is a symlink; list the real path"):
		return PathLink
	case why == MountUnsafe(p):
		return PathBadChar
	case starts("it is your home directory"):
		return PathHome
	case starts("it contains your home directory"):
		return PathHoldsHome
	case starts("inside "):
		return PathHostSecrets
	case starts("it is "), starts("it contains "): // protectedOverlapHintAt, "it is inside " too
		return PathProtected
	case starts("contains a unix socket or named pipe"):
		return PathIPC
	case starts("too large to scan"):
		return PathTooLarge
	}
	return ""
}

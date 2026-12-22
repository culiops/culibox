package box

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
)

// The walk of a path (#404). A box can change any name in a folder it can write,
// so the folder a Host session starts in can be redirected by a box over any
// folder the kernel looks a name up in while it resolves the path, not only by
// one over where the path ends: a link in the path's spelling that sits in the
// box's folder, or a link that a chain of links passes through there. The Desk
// hold (internal/desk Contains, for live sessions) and ClaimCovering (for idle
// boxes) both judge a Host folder by this walk.

// maxLinkHops is how many links WalkPath follows before it gives up, as
// filepath.EvalSymlinks does: a loop, or a longer chain, is an error.
const maxLinkHops = 255

// Walk is a path resolved one name at a time, as the kernel does (#404).
type Walk struct {
	// Folder is the path resolved. When part of it does not exist (or a name
	// that is not a folder has more names after it), it is the nearest folder
	// that does, resolved, with the rest joined on as spelled.
	Folder string
	// Looked is each folder the walk looked a name up in, in order, once each.
	// Without links these are Folder's parents; a link adds the folder it sits
	// in and the folders of its target.
	Looked []string
}

// Forms is Folder and each folder in Looked: a box over one of them, or over a
// parent of one, can write the folder the path leads to or swap a name the walk
// read for a link.
func (w Walk) Forms() []string {
	return append(append([]string(nil), w.Looked...), w.Folder)
}

// WalkPath resolves p, made absolute and cleaned first (as the spawn does with
// its folder), the way the kernel does: each name is read with Lstat, a link is
// replaced by its target (relative to the link's folder, or absolute), and `..`
// in a target goes to the parent of the folder reached so far. A missing name
// ends the walk (see Walk.Folder), as does a name that is not a folder with more
// names after it. More than maxLinkHops links (a loop) is an error wrapping
// syscall.ELOOP, and a name that cannot be read (EACCES, a name too long) is
// that error: callers fail closed on both. For a cleaned path that exists,
// Folder is what filepath.EvalSymlinks answers, which Wrap resolves a workspace
// with.
func WalkPath(p string) (Walk, error) {
	abs, err := filepath.Abs(p)
	if err != nil {
		return Walk{}, err
	}
	root := string(filepath.Separator)
	var w Walk
	seen := map[string]bool{}
	names := splitNames(abs)
	cur, hops := root, 0
	for len(names) > 0 {
		name := names[0]
		names = names[1:]
		switch name {
		case ".":
			continue
		case "..":
			cur = filepath.Dir(cur)
			continue
		}
		if !seen[cur] {
			seen[cur] = true
			w.Looked = append(w.Looked, cur)
		}
		next := filepath.Join(cur, name)
		fi, err := diskLstat(next)
		if errors.Is(err, fs.ErrNotExist) {
			w.Folder = filepath.Join(append([]string{next}, names...)...)
			return w, nil
		}
		if err != nil {
			return Walk{}, err
		}
		if fi.Mode()&fs.ModeSymlink == 0 {
			if !fi.IsDir() && len(names) > 0 {
				w.Folder = filepath.Join(append([]string{next}, names...)...)
				return w, nil
			}
			cur = next
			continue
		}
		if hops++; hops > maxLinkHops {
			return Walk{}, &fs.PathError{Op: "walk", Path: abs, Err: syscall.ELOOP}
		}
		target, err := os.Readlink(next)
		if err != nil {
			return Walk{}, err
		}
		if target == "" { // no system makes one; read as dangling
			w.Folder = filepath.Join(append([]string{next}, names...)...)
			return w, nil
		}
		if filepath.IsAbs(target) {
			cur = root
		}
		names = append(splitNames(target), names...)
	}
	w.Folder = cur
	return w, nil
}

// splitNames is p's names, empty ones dropped.
func splitNames(p string) []string {
	var out []string
	for _, n := range strings.Split(p, string(filepath.Separator)) {
		if n != "" {
			out = append(out, n)
		}
	}
	return out
}

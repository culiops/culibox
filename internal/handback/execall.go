package handback

// Some disks give every file the exec bit: NTFS, exFAT, FAT, a network share, a
// Windows drive under WSL. There the bit says nothing about what can run, so a
// walk would flag every text file a session wrote, each session, and a list like
// that gets dismissed (#423).
//
// The walk holds those flags back, and reports one line instead (Report.ExecAll),
// only when both are true:
//   - the filesystem type of the root is one that can give every file the bit
//     (forcesExecType). The type alone is not enough: some of them can keep real
//     modes (9p with metadata, sshfs);
//   - every regular file the walk saw on the root's device has the bit. The bits
//     alone are not enough: a box can set them.
//
// Only a flag for a file with no "#!" line and nothing else against it is held.
// Programs, "#!" scripts, archives, disguised files and set-id bits are told by
// more than the exec bit and stay flags.

import (
	"bytes"
	"io"
	"io/fs"
	"path"
	"slices"
	"strings"
	"syscall"
	"time"
)

// execForcingRoot is the filesystem-type lookup on the opened root; a test
// replaces it.
var execForcingRoot = execForcingFS

// deviceOf is the device a file is on; a test replaces it.
var deviceOf = func(fi fs.FileInfo) (uint64, bool) {
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok || st == nil {
		return 0, false
	}
	return uint64(st.Dev), true
}

// heldFile is a file whose only flag is "exec bit, no #! line", kept until the
// walk has ended: its raw path and what lstat saw.
type heldFile struct {
	path string
	name string // the path as the record shows it (offerHeld)
	lst  fs.FileInfo
}

// lookUpRoot sets execAll and rootDev. Any doubt leaves execAll off: every flag
// is then offered.
func (s *scanner) lookUpRoot() {
	f, err := s.r.Open(".")
	if err != nil {
		return
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil || !execForcingRoot(f) {
		return
	}
	s.rootDev, s.execAll = deviceOf(st)
}

func (s *scanner) onRootDevice(fi fs.FileInfo) bool {
	dev, ok := deviceOf(fi)
	return ok && dev == s.rootDev
}

// noteMode turns execAll off at the first regular file on the root's device that
// lacks the exec bit: the bit means something on this disk.
func (s *scanner) noteMode(lst fs.FileInfo) {
	if s.execAll && lst.Mode().IsRegular() && lst.Mode().Perm()&0o111 == 0 && s.onRootDevice(lst) {
		s.execAll = false
	}
}

// hold keeps a flag back while execAll still stands, and reports whether it did.
// It is not hashed yet: most likely it is never listed, and hashing it would
// spend the budget of the flags that are.
func (s *scanner) hold(p string, lst fs.FileInfo, classes []Class, detail string) bool {
	if !s.execAll || detail != noShebangDetail || !slices.Equal(classes, []Class{ClassScript}) || !s.onRootDevice(lst) {
		return false
	}
	s.held = append(s.held, heldFile{path: p, lst: lst})
	return true
}

// offerHeld offers the held flags, after all: a file without the bit turned up.
// They go in path order, their order among themselves, so the set counts what
// does not fit as it does during the walk.
func (s *scanner) offerHeld() {
	for i := range s.held {
		s.held[i].name = SanitizePath(s.held[i].path) // once: a sort asks many times
	}
	slices.SortFunc(s.held, func(a, b heldFile) int { return strings.Compare(a.name, b.name) })
	for _, h := range s.held {
		s.flags.Offer(Flag{Path: h.name, Classes: []Class{ClassScript}, Detail: noShebangDetail},
			func(fl *Flag) { s.hashHeld(fl, h) })
	}
}

// hashHeld reads a held file again and hashes it. The verdict is taken from the
// same read, so a file rewritten since the walk (into a "#!" script, say) is not
// recorded under the old verdict with the new content's hash.
func (s *scanner) hashHeld(fl *Flag, h heldFile) {
	switch {
	case s.ctx.Err() != nil:
		fl.HashNote = noteCancel
		return
	case time.Since(s.start) > s.lim.Budget:
		fl.HashNote = noteBudget
		return
	}
	f, head, mode, ok := readHead(s.r, h.path, h.lst)
	if !ok {
		fl.HashNote = noteUnread
		return
	}
	defer f.Close()
	if classes, detail := Classify(path.Base(h.path), mode, head); len(classes) > 0 {
		fl.Classes, fl.Detail = classes, SanitizePath(detail)
	}
	fl.SHA256, fl.HashNote = s.hashOpen(io.MultiReader(bytes.NewReader(head), f), h.lst.Size())
}

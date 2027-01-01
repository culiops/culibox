package egress

import (
	_ "embed"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"net"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"sync"

	"github.com/culiops/culibox/internal/box"
	"github.com/culiops/culibox/internal/boxsock"
	"github.com/culiops/culibox/internal/netlimit"
)

// On Linux a box has no network (#491). Its only way out is a unix socket of its
// own, in a folder the box mounts read-only at box.EgressMountDest. The folder
// also holds the program that copies bytes from the box's loopback to the socket
// (fwd.js) and the script every box's command starts through (run). They come
// with this binary, so they need no box image of their own.

//go:embed fwd.js
var fwdJS string

//go:embed run.sh
var runSh string

const boxSockName = "s"

// boxFiles are the two files of a box's folder, name to text: dir is the folder
// as the box sees it, node the box's node.
func boxFiles(dir, node string, port int) map[string]string {
	fill := strings.NewReplacer("@DIR@", dir, "@NODE@", node, "@PORT@", strconv.Itoa(port))
	return map[string]string{"fwd.js": fill.Replace(fwdJS), "run": fill.Replace(runSh)}
}

// boxSockets keeps one open socket for each box that may run.
type boxSockets struct {
	stateRoot string
	files     map[string]string
	serve     func(l net.Listener, box string) error
	write     func(root *os.Root, name, text string) error // writeBoxFile; tests replace it
	logf      func(format string, args ...any)

	mu     sync.Mutex
	total  *netlimit.Shared // over every box's socket, and the old network's listener
	perBox int
	open   map[string]net.Listener // box name → its listener
	closed bool
}

func newBoxSockets(stateRoot string, port int, serve func(net.Listener, string) error) *boxSockets {
	b := &boxSockets{stateRoot: stateRoot, files: boxFiles(box.EgressMountDest, box.InBoxNode, port), serve: serve,
		write: writeBoxFile, logf: log.Printf, open: map[string]net.Listener{}}
	b.setLimits(MaxProxyConns, MaxProxyConnsPerSource)
	return b
}

func (b *boxSockets) setLimits(total, perBox int) {
	b.mu.Lock()
	b.total, b.perBox = netlimit.NewShared(total), perBox
	b.mu.Unlock()
}

// openBox opens name's socket and writes its files. Once is enough: a second
// call for an open box does nothing.
func (b *boxSockets) openBox(name string) error {
	dirName := boxsock.DirName(name)
	if dirName == "" {
		return fmt.Errorf("egress: %q is not a box name", name)
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.closed {
		return errors.New("egress: service is closed")
	}
	if b.open[name] != nil {
		return nil
	}
	l, dir, err := boxsock.Listen("egress", b.stateRoot, box.EgressDirRel+"/"+dirName, boxSockName, boxsock.MaxPath)
	if err != nil {
		return err
	}
	if err := b.writeFiles(dir); err != nil {
		l.Close()
		if box.IsStepName(name) {
			b.removeDir(name)
		}
		return fmt.Errorf("egress: preparing the way out of box %s: %w", name, err)
	}
	l = b.total.Listener(netlimit.ListenerWithNotice(l, b.perBox, func() {
		b.logf("egress: box %s is at its limit of %d open connections; further ones wait until one closes", name, b.perBox)
	}))
	b.open[name] = l
	go b.run(l, name)
	return nil
}

// run serves l until it is closed. A listener that stops by itself is forgotten,
// so that the next openBox makes a new one.
func (b *boxSockets) run(l net.Listener, name string) {
	err := b.serve(l, name)
	b.mu.Lock()
	ours := b.open[name] == l
	if ours {
		delete(b.open, name)
	}
	b.mu.Unlock()
	if ours {
		l.Close()
		if !errors.Is(err, http.ErrServerClosed) {
			b.logf("egress: the socket of box %s stopped: %v", name, err)
		}
	}
}

func (b *boxSockets) writeFiles(dir string) error {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer root.Close()
	for name, text := range b.files {
		// Already right: a box that outlived a restart needs no free disk space.
		if fi, err := root.Lstat(name); err == nil && fi.Mode().IsRegular() && fi.Mode().Perm() == 0o600 {
			if have, err := root.ReadFile(name); err == nil && string(have) == text {
				continue
			}
		}
		if err := b.write(root, name, text); err != nil {
			return err
		}
	}
	return nil
}

// writeBoxFile puts text in name, whole or not at all: a running box may be
// reading the file this replaces.
func writeBoxFile(root *os.Root, name, text string) error {
	tmp := "." + name
	if err := root.Remove(tmp); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	f, err := root.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	_, err = f.WriteString(text)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = root.Rename(tmp, name)
	}
	if err != nil {
		root.Remove(tmp)
	}
	return err
}

// closeBox closes name's socket. A session box's folder stays: a running box
// mounts it, and a new folder would not show through that mount. A step's name
// is never used again, so its folder goes.
func (b *boxSockets) closeBox(name string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	l := b.open[name]
	if l == nil {
		return
	}
	delete(b.open, name)
	l.Close()
	if box.IsStepName(name) {
		b.removeDir(name)
	}
}

func (b *boxSockets) isOpen(name string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.open[name] != nil
}

// removeBoxDir removes the folder of a box that is gone for good.
func (b *boxSockets) removeBoxDir(name string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.open[name] != nil {
		return fmt.Errorf("egress: box %s is open", name)
	}
	return b.removeDir(name)
}

// removeDir removes name's folder and the files this package puts there, by
// name and through an os.Root: anything else in it keeps it.
func (b *boxSockets) removeDir(name string) error {
	dirName := boxsock.DirName(name)
	if dirName == "" {
		return fmt.Errorf("egress: %q is not a box name", name)
	}
	return b.removeDirName(dirName)
}

func (b *boxSockets) removeDirName(dirName string) error {
	root, err := os.OpenRoot(b.stateRoot)
	if err != nil {
		return err
	}
	defer root.Close()
	dir := path.Join(box.EgressDirRel, dirName)
	rm := func(name string) {
		if err == nil {
			if rerr := root.Remove(name); rerr != nil && !errors.Is(rerr, fs.ErrNotExist) {
				err = rerr
			}
		}
	}
	rm(path.Join(dir, boxSockName))
	for name := range b.files {
		rm(path.Join(dir, "."+name))
		rm(path.Join(dir, name))
	}
	rm(dir)
	if err != nil {
		b.logf("egress: removing a box's folder: %v", err)
	}
	return err
}

// sweepStepDirs removes what a crash left of step boxes. Only folders no open
// step uses; a session box's folder (12 hex) is never a step's (16).
func (b *boxSockets) sweepStepDirs() {
	ents, err := os.ReadDir(filepath.Join(b.stateRoot, filepath.FromSlash(box.EgressDirRel)))
	if err != nil {
		return // no box ever had one
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, e := range ents {
		name := box.StepNamePrefix + e.Name()
		if box.IsStepName(name) && b.open[name] == nil {
			b.removeDirName(e.Name())
		}
	}
}

// shut closes every socket; later openBox calls fail.
func (b *boxSockets) shut() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.closed = true
	for name, l := range b.open {
		delete(b.open, name)
		l.Close()
		if box.IsStepName(name) {
			b.removeDir(name)
		}
	}
}

var errNoSockets = errors.New("egress: boxes have no sockets of their own here")

// HasSockets: each box gets a socket of its own and no network (Linux).
func (s *Service) HasSockets() bool { return s.boxes != nil }

// OpenBox makes box name's way out ready: its folder (BoxDir), the files in it
// and the socket, served. It may be called again for an open box. After an error
// the box must not start.
func (s *Service) OpenBox(name string) error {
	if s.boxes == nil {
		return errNoSockets
	}
	return s.boxes.openBox(name)
}

// CloseBox closes box name's socket once its container is gone.
func (s *Service) CloseBox(name string) {
	if s.boxes != nil {
		s.boxes.closeBox(name)
	}
}

// BoxOpen reports whether box name's socket is open.
func (s *Service) BoxOpen(name string) bool { return s.boxes != nil && s.boxes.isOpen(name) }

// BoxDir is box name's folder on this host, which the box mounts at
// box.EgressMountDest; "" without sockets or for a name that is not a box's.
func (s *Service) BoxDir(name string) string {
	dirName := boxsock.DirName(name)
	if s.boxes == nil || dirName == "" {
		return ""
	}
	return filepath.Join(s.boxes.stateRoot, filepath.FromSlash(box.EgressDirRel), dirName)
}

// RemoveBoxDir removes the folder of a box that is gone for good; an error when
// its socket is open.
func (s *Service) RemoveBoxDir(name string) error {
	if s.boxes == nil {
		return errNoSockets
	}
	return s.boxes.removeBoxDir(name)
}

// SweepStepDirs removes the folders a crash left of app step boxes.
func (s *Service) SweepStepDirs() {
	if s.boxes != nil {
		s.boxes.sweepStepDirs()
	}
}

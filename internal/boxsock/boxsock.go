// Package boxsock binds one unix socket for one box, in a folder of its own that
// the box mounts read-only. The credential broker and the egress proxy both tell
// a box by the socket a request arrives on.
package boxsock

import (
	"errors"
	"fmt"
	"io/fs"
	"net"
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/culiops/culibox/internal/box"
)

// MaxPath is the longest absolute unix socket path that can be bound. Linux
// sun_path is 108 bytes including the NUL; Go refuses a 108 byte path
// (syscall_linux.go), so 107 is the most that works.
const MaxPath = 107

// DirName is the folder name of boxName, or "" when the name is neither a
// session box's nor an app step box's. A session box keeps the last 12 hex
// (box.BrokerDir); a step box has its whole 16 hex, so it never shares a folder
// with a session box. Only a checked name becomes a path component.
func DirName(boxName string) string {
	switch {
	case box.IsBoxName(boxName):
		return boxName[len(boxName)-12:]
	case box.IsStepName(boxName):
		return boxName[len(box.StepNamePrefix):]
	}
	return ""
}

// Listen binds a unix socket at <stateRoot>/<rel>/<name>: the
// directories under stateRoot are created 0700 (each verified to be a plain
// directory, so a planted symlink is refused instead of followed), a stale
// socket is replaced, and the socket is 0600. Every write goes through os.Root.
// max is the longest socket path the OS binds. who starts every error ("broker").
// It returns the directory (what a box mounts).
func Listen(who, stateRoot, rel, name string, max int) (net.Listener, string, error) {
	l, dir, err := listen(stateRoot, rel, name, max)
	if err != nil {
		return nil, "", fmt.Errorf("%s: %w", who, err)
	}
	return l, dir, nil
}

func listen(stateRoot, rel, name string, max int) (l net.Listener, dir string, err error) {
	dir = filepath.Join(stateRoot, filepath.FromSlash(rel))
	sock := filepath.Join(dir, name)
	// Fail closed before anything is created: sun_path is short and the state
	// root is user-configurable. Nothing is truncated or bound elsewhere.
	if n := len(sock); n > max {
		return nil, "", fmt.Errorf("the socket path %s is %d bytes; a unix socket path holds at most %d. Use a shorter data directory", sock, n, max)
	}
	root, err := os.OpenRoot(stateRoot)
	if err != nil {
		return nil, "", fmt.Errorf("opening state root: %w", err)
	}
	defer root.Close()
	cur := ""
	for _, part := range strings.Split(rel, "/") {
		cur = path.Join(cur, part)
		if err := root.Mkdir(cur, 0o700); err != nil && !errors.Is(err, fs.ErrExist) {
			return nil, "", err
		}
		if fi, err := root.Lstat(cur); err != nil || !fi.IsDir() {
			return nil, "", fmt.Errorf("%s is not a plain directory", cur)
		}
		if strings.Contains(cur, "/") { // the first folder is shared with other files of its owner
			if err := root.Chmod(cur, 0o700); err != nil {
				return nil, "", err
			}
		}
	}
	sockRel := rel + "/" + name
	// A stale socket from a crash is replaced; the instance lock rules out a live peer.
	if err := root.Remove(sockRel); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, "", fmt.Errorf("removing stale socket: %w", err)
	}
	// bind(2) cannot go through an os.Root, so this is the one path resolved by
	// name. It is only built after every directory was created or verified
	// through the Root above, and each is 0700 and ours.
	l, err = net.Listen("unix", sock)
	if err != nil {
		return nil, "", fmt.Errorf("listening on %s: %w", sock, err)
	}
	if err := root.Chmod(sockRel, 0o600); err != nil {
		l.Close()
		return nil, "", err
	}
	return l, dir, nil
}

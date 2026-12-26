package box

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"strconv"
	"strings"
	"time"
)

// The mount check of a reused box (#442) reads the box's mount table from
// outside the box: /proc/<pid>/mountinfo of the box's first process, as the
// kernel of the docker daemon writes it (on the host on Linux, in the box VM on
// macOS). Nothing runs in the box, so no process of the agent there can change
// what the check reads, and the table is readable whatever that process's user
// or dumpable state. The agent has no capabilities and cannot mount, so every
// bind in the table is docker's.

// maxMountTable caps a mount table, in bytes. A box has some tens of entries and
// a busy host some thousands of about 150 bytes, so 4 MiB is far above both; a
// table over it is refused, not read in part.
const maxMountTable = 4 << 20

// parseMountTable reads a whole mount table, strictly, per proc(5):
// "id parent major:minor root mountpoint options [optional fields] - fstype
// source superoptions", one line each, fields split by one space. Any line that
// does not parse fails the whole table, as does an empty table, one over
// maxMountTable and one whose last line has no newline (a read cut short): an
// entry skipped would read as a mount that is not there. The error names the
// line, never its text, which holds paths. (parseMountInfo, the in-place walk's
// reader, is more lenient about the fields it does not use.)
func parseMountTable(b []byte) ([]mountEntry, error) { return parseTable(b, false) }

// parseTable is parseMountTable. With spaces the last field, the super options, may
// hold some: the kernel prints the options of some file systems as they were given
// (a Windows path of WSL), and no field that is used comes after it.
func parseTable(b []byte, spaces bool) ([]mountEntry, error) {
	switch {
	case len(b) > maxMountTable:
		return nil, fmt.Errorf("the mount table is over %d bytes", maxMountTable)
	case len(b) == 0:
		return nil, errors.New("the mount table is empty")
	case b[len(b)-1] != '\n':
		return nil, errors.New("the mount table is cut short")
	}
	lines := strings.Split(string(b[:len(b)-1]), "\n")
	out := make([]mountEntry, 0, len(lines))
	for i, line := range lines {
		e, ok := parseMountLine(line, spaces)
		if !ok {
			return nil, fmt.Errorf("line %d of the mount table is not a mount entry", i+1)
		}
		out = append(out, e)
	}
	return out, nil
}

// parseMountLine reads one mount table line; ok is false unless every field has
// its shape. The source after the separator may be empty (the kernel prints the
// source a mount was given as it is); no other field may be. spaces is parseTable's.
func parseMountLine(line string, spaces bool) (mountEntry, bool) {
	f := strings.Split(line, " ")
	sep := -1
	for i := 6; i < len(f); i++ {
		if f[i] == "-" {
			sep = i
			break
		}
	}
	if n := len(f) - sep - 1; sep < 0 || n < 3 || (n > 3 && !spaces) || f[sep+1] == "" || f[sep+3] == "" || f[5] == "" {
		return mountEntry{}, false
	}
	for _, opt := range f[6:sep] {
		if opt == "" {
			return mountEntry{}, false
		}
	}
	maj, min, ok := strings.Cut(f[2], ":")
	if !digits(f[0]) || !digits(f[1]) || !ok || !digits(maj) || !digits(min) {
		return mountEntry{}, false
	}
	id, ierr := strconv.Atoi(f[0])
	parent, perr := strconv.Atoi(f[1])
	root, rerr := unescapeMount(f[3])
	point, merr := unescapeMount(f[4])
	if errors.Join(ierr, perr, rerr, merr) != nil || root == "" || !strings.HasPrefix(point, "/") {
		return mountEntry{}, false
	}
	return mountEntry{id: id, parent: parent, dev: f[2], root: root, point: point}, true
}

// visibleAt is the entry at mount point p (cleaned): the last one listed there,
// which is on top of any earlier one. ok is false when no mount has p as its
// mount point: a path below one is not its own entry.
func visibleAt(t []mountEntry, p string) (mountEntry, bool) {
	p = path.Clean(p)
	for i := len(t) - 1; i >= 0; i-- {
		if t[i].point == p {
			return t[i], true
		}
	}
	return mountEntry{}, false
}

// containerID reports whether id is a full docker container id: 64 lowercase
// hex digits.
func containerID(id string) bool {
	if len(id) != 64 {
		return false
	}
	for i := 0; i < len(id); i++ {
		if (id[i] < '0' || id[i] > '9') && (id[i] < 'a' || id[i] > 'f') {
			return false
		}
	}
	return true
}

// tableNamesBox refuses a table that is not the box's own: its /etc/hostname
// must be the bind docker makes of the container's own hostname file, whose root
// ends in /containers/<id>/hostname, with id the box's full container id. This
// rules out a pid that another process took over after the box's first process
// ended, and one numbered in another pid namespace (a rootless daemon started
// with its own).
func tableNamesBox(t []mountEntry, id string) error {
	if !containerID(id) {
		return errors.New("docker gave no full id for the box")
	}
	e, ok := visibleAt(t, "/etc/hostname")
	if !ok || !strings.HasSuffix(e.root, "/containers/"+id+"/hostname") {
		return errors.New("the mount table read is not the box's own")
	}
	return nil
}

// hostShows reports whether box entry e is the bind of what the host has at
// host path p now: e is on the filesystem of the host mount p lives on (found
// as the kernel finds it, mountOf), and its root is p's path inside that
// filesystem (fsPath: the host mount's root joined with p below its mount
// point, so a bind-mounted /home or a subvolume's root is accounted for). A host
// folder deleted or moved aside since the bind was made gives a root that ends
// in //deleted or is the folder's new path, so it differs. A host mount whose
// own root is not a clean absolute path (itself deleted) holds nothing, and
// neither does a p that is not absolute and clean. Both device numbers come
// from mount tables: on btrfs, stat's per-subvolume device is not the table's.
func hostShows(host []mountEntry, e mountEntry, p string) bool {
	if !strings.HasPrefix(p, "/") || path.Clean(p) != p {
		return false
	}
	hm := mountOf(host, p)
	if hm == nil || !strings.HasPrefix(hm.root, "/") || path.Clean(hm.root) != hm.root || e.dev != hm.dev {
		return false
	}
	return e.root == fsPath(hm, p)
}

// procMountTables reads the two mount tables the reused-box check compares where
// no hook reads them (Options.MountTables nil, Linux): this process's own (the
// host's view, for the root a host path has inside its filesystem) and the one
// of the box's first process pid, once it has looked up each host path of look
// (see readProcMountTables). A var so the tests can serve the fake client's.
var procMountTables = readProcMountTables

// readProcMountTables is procMountTables on this host's /proc, each table read
// with readMountTable's cap. Off Linux there is no /proc: it fails, and the
// check with it, which is why a box manager with a VM (macOS) sets
// Options.MountTables.
//
// Before either table is read it looks up each path of look (lookUpHostPath,
// what it finds dropped): on a network filesystem the kernel learns that a path
// was replaced on the server only when something looks it up, and drops the
// binds made on the stale entry then. Read first, the box's table would still
// show the bind of a guard no longer there, which the agent's next touch would
// drop. The in-box stat this check replaced was such a lookup, and refused when
// it could not run. So a lookup that fails for another reason than the path
// being gone (a folder the agent made unsearchable, a symlink put above the
// leaf) is an error here, before any table is read, and the check fails
// closed: the walk stopped above the leaf, so a stale bind could still be in
// the table.
//
// The box manager's lock is held, so the lookups have a time limit (ToolReads): a
// hungPathError names the path whose disk did not answer.
func readProcMountTables(_ context.Context, pid int, look []string) (host, box []byte, err error) {
	if pid <= 0 {
		return nil, nil, errors.New("no process id for the box")
	}
	if err := lookUpAll(look); err != nil {
		return nil, nil, err
	}
	if box, err = readMountTable("/proc/" + strconv.Itoa(pid) + "/mountinfo"); err != nil {
		return nil, nil, err
	}
	if host, err = readMountTable("/proc/self/mountinfo"); err != nil {
		return nil, nil, err
	}
	return host, box, nil
}

// hungPathError is a lookup of the host path that got no answer in time; err is
// an ErrFolderNoAnswer.
type hungPathError struct {
	path string
	err  error
}

func (e *hungPathError) Error() string { return "looking up " + e.path + ": " + e.err.Error() }
func (e *hungPathError) Unwrap() error { return e.err }

// lookUpAll is lookUpHostPath of each of paths in turn, up to the first error, in
// one time limit for all.
func lookUpAll(paths []string) error {
	r, lookUp := ToolReads, lookUpHostPath
	giveUp := time.Now().Add(r.Answer)
	for _, p := range paths {
		_, err := inTime(r, folderReadKey{path: p}, r.Answer, giveUp, func() (struct{}, error) { return struct{}{}, lookUp(p) })
		if errors.Is(err, ErrFolderNoAnswer) {
			return &hungPathError{p, err}
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// lookUpHostPath looks host path p up, every component down to the leaf, with
// no symlink followed (lookUpNoFollow, Linux only), and drops what it finds: a
// path that is gone is a lookup too, and nil. Any other failure is an error. A
// var so a test can see when it runs.
var lookUpHostPath = lookUpNoFollow

// readMountTable reads file p, at most one byte over maxMountTable, so a table
// over the cap is refused by parseMountTable and never read whole. A var so a
// test can see when it runs.
var readMountTable = func(p string) ([]byte, error) {
	f, err := os.Open(p)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return io.ReadAll(io.LimitReader(f, maxMountTable+1))
}

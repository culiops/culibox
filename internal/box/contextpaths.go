package box

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
)

// A context path is a host directory or file a boxed agent can read, mounted
// read-only at the same path. These checks run on the host before that mount
// is made, at profile save and again at spawn.

// ctxPathError is a context_paths refusal: it wraps ErrUnboxableWorkspace, so a
// caller can classify it, and reads as "context_paths <p>: <why>". rule is the
// rule that refused, for ContextPathRefusal; "" when it has no name.
type ctxPathError struct {
	msg  string
	rule PathRefusal
}

func (e *ctxPathError) Error() string { return e.msg }
func (e *ctxPathError) Unwrap() error { return ErrUnboxableWorkspace }

func ctxPathRefuse(rule PathRefusal, p, format string, a ...any) error {
	return &ctxPathError{msg: "context_paths " + p + ": " + fmt.Sprintf(format, a...), rule: rule}
}

// PathRefusal names the rule CheckContextPathID refused a path by, for a caller
// that words the refusal itself. "" is a refusal none of these names, such as a
// path that changed during the check.
type PathRefusal string

const (
	PathGone        PathRefusal = "gone"         // nothing is there
	PathNotFolder   PathRefusal = "not_folder"   // neither a folder nor a regular file
	PathUnreadable  PathRefusal = "unreadable"   // it, a parent or a folder in it cannot be read
	PathLink        PathRefusal = "link"         // a component is a symlink
	PathBadChar     PathRefusal = "bad_char"     // MountUnsafe
	PathHome        PathRefusal = "home"         // the home folder
	PathHoldsHome   PathRefusal = "holds_home"   // a parent of it
	PathHostSecrets PathRefusal = "host_secrets" // at or in one of hostSocketDirs
	PathProtected   PathRefusal = "protected"    // overlaps a ProtectedDir
	PathIPC         PathRefusal = "ipc"          // holds a socket or a named pipe
	PathTooLarge    PathRefusal = "too_large"    // too many entries to scan
)

// ContextPathRefusal is the rule behind err, an answer of CheckContextPathID.
func ContextPathRefusal(err error) PathRefusal {
	var refused *ctxPathError
	if errors.As(err, &refused) {
		return refused.rule
	}
	return ""
}

// ErrContextMountChanged marks a box refused because a context mount, seen from
// inside the box, is not the path that was checked on the host.
var ErrContextMountChanged = errors.New("context mount is not the checked path")

// ctxMountError is the ErrContextMountChanged refusal: a ctxPathError (so it is
// ErrUnboxableWorkspace too) that also reports ErrContextMountChanged.
type ctxMountError struct{ ctxPathError }

func (e *ctxMountError) Is(target error) bool { return target == ErrContextMountChanged }

// ctxMountChanged is the refusal for context path p, with why saying what the
// in-box check found. Its text is "context_paths <p>: <why>; refusing".
func ctxMountChanged(p, why string) error {
	return &ctxMountError{ctxPathError{msg: "context_paths " + p + ": " + why + "; refusing"}}
}

// FileID is a file's identity on its filesystem. A bind mount shares its
// source's, so the identity of a mount's destination inside the box says
// whether docker mounted the path that was checked.
//
// Dev and Ino alone are not enough: ext4 gives a freed inode number to the next
// file, so an editor that saves by rename can bring a path back to the dev:ino
// it had two saves earlier (measured on ext4, #400). Birth, the file's birth
// time in nanoseconds since the epoch, tells the two files apart. It is 0 when
// unknown: the filesystem keeps none (stat prints 0), or the reading had no way
// to get it (a FileInfo, a macOS host).
//
// FileID cannot be compared with == (the blank field): Same is the one rule.
type FileID struct {
	Dev, Ino uint64
	Birth    int64
	_        [0]func()
}

// Same is the one equality of identities: the same device and inode, and the
// same birth time unless either side does not know it. Strictly stronger than
// dev:ino, never weaker.
func (a FileID) Same(b FileID) bool {
	return a.Dev == b.Dev && a.Ino == b.Ino && (a.Birth == 0 || b.Birth == 0 || a.Birth == b.Birth)
}

// inBoxStatFormat is the in-box stat's format: "<dev>:<ino>:<sec>.<nsec>", the
// birth time last. GNU stat prints 0.000000000 for a birth time it does not
// know (coreutils 9.1 on /proc, measured), which parseIDLine reads as unknown.
const inBoxStatFormat = "%d:%i:%.9W"

// maxBirthSec is the largest birth second taken: with any nanoseconds added it
// still fits an int64 (the year 2262).
const maxBirthSec = (1<<63-1)/1_000_000_000 - 1

// parseIDLine reads one line of the in-box stat (inBoxStatFormat). Strict:
// "<dev>:<ino>:<sec>.<9 digits>" in decimal, or "<dev>:<ino>:0" for a birth time
// stat does not know. Anything else is not an identity (ok false).
func parseIDLine(s string) (id FileID, ok bool) {
	parts := strings.Split(s, ":")
	if len(parts) != 3 {
		return FileID{}, false
	}
	dev, derr := strconv.ParseUint(parts[0], 10, 64)
	ino, ierr := strconv.ParseUint(parts[1], 10, 64)
	if derr != nil || ierr != nil {
		return FileID{}, false
	}
	birth, ok := parseBirth(parts[2])
	if !ok {
		return FileID{}, false
	}
	return FileID{Dev: dev, Ino: ino, Birth: birth}, true
}

// parseBirth reads stat's %.9W: "<sec>.<9 digits>", or "0"; 0 is unknown.
func parseBirth(s string) (int64, bool) {
	if s == "0" {
		return 0, true
	}
	sec, frac, ok := strings.Cut(s, ".")
	if !ok || len(frac) != 9 || !digits(sec) || !digits(frac) {
		return 0, false
	}
	n, err := strconv.ParseInt(sec, 10, 64)
	if err != nil || n > maxBirthSec {
		return 0, false
	}
	ns, _ := strconv.ParseInt(frac, 10, 64)
	return n*1e9 + ns, true
}

// digits reports whether s is one or more ASCII digits (no sign, no space).
func digits(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

// checkMountIDs compares, for the running box name, the identity of every
// mount in ms that carries an ID with the one recorded on the host (Linux) or
// read in the box VM (macOS, see fillVMIDs). ms is the workspace first, then the
// extra mounts. Docker follows symlinks in a bind source, so a path flipped to a
// link between that read and `docker run` would mount the link's target; this
// catches it before the agent starts. Mounts without an ID or born cost
// nothing. The guards of the workspace without born are compared only when
// guards is set (see skipGuard); created says the box is this spawn's.
//
// Only where the box's side comes from depends on created. A box this spawn
// created runs nothing of the agent yet (the agent starts once ensure
// returns), so one `docker exec` of stat in it reads every identity
// (inBoxShown). A box found running may have the agent's processes in it, as
// the box's own user, and those can alter what a process of that user prints:
// it is never exec'd into. Its mount table is read from outside instead, as the
// daemon's kernel writes it (tableShown, #442).
//
// A mount with born (a reused box's record, see withBorn) is first compared
// with born, the file its bind was made on (#400): the kernel detaches a bind
// nested in the workspace once its host path is replaced, moved aside or
// deleted, and the box then shows the host's current file, writable, which
// matches the host's ID again. Any other identity there refuses (mountDropped).
// A guard that matches is done; any other mount is then compared with ID too, as
// one without born is. Caller holds opMu.
func (m *Manager) checkMountIDs(ctx context.Context, name string, ms []Mount, created, guards bool) error {
	var checked []Mount
	for _, mt := range ms {
		if (mt.ID != nil || mt.born != nil) && !skipGuard(mt, guards) {
			checked = append(checked, mt)
		}
	}
	if len(checked) == 0 {
		return nil
	}
	var shown func(i int, mt Mount) (FileID, error)
	var err error
	if created {
		shown, err = m.inBoxShown(ctx, name, checked)
	} else {
		shown, err = m.tableShown(ctx, name, checked)
	}
	if err != nil {
		return err
	}
	for i, mt := range checked {
		got, err := shown(i, mt)
		if err != nil {
			return err
		}
		if mt.born != nil {
			if !got.Same(*mt.born) {
				return mountDropped(mt)
			}
			if mt.kind == mountGuard || mt.ID == nil {
				continue
			}
		}
		if !got.Same(*mt.ID) {
			return m.mountChanged(mt, created, nil)
		}
	}
	return nil
}

// inBoxShown reads, with one `docker exec` of stat in box name as its own user,
// what the box shows at each checked mount, paths as argv (no shell). For a box
// this spawn created only (see checkMountIDs), so no mount carries born: born
// is a reused box's record (withBorn and bornOnly run only for a box found
// running). It returns the identity of the i-th checked mount, or the refusal
// for it, or (err) the refusal of the whole batch.
func (m *Manager) inBoxShown(ctx context.Context, name string, checked []Mount) (func(int, Mount) (FileID, error), error) {
	// /usr/bin/stat by absolute path: a bare "stat" resolves through the box PATH,
	// which has the agent-writable ~/go/bin ahead of /usr/bin, so the agent could
	// plant a stat that prints whatever identity the check expects.
	args := []string{"exec", name, "/usr/bin/stat", "-c", inBoxStatFormat, "--"}
	for _, mt := range checked {
		args = append(args, mt.Box)
	}
	// Stdout only: stderr noise on a successful exec would shift the lines below.
	out, err := m.opts.Client.Stdout(ctx, args)
	if err != nil {
		return nil, m.mountChanged(checked[0], true, err)
	}
	lines := strings.Split(out, "\n")
	return func(i int, mt Mount) (FileID, error) {
		// A check that did not run (its answer is missing or no identity) is not
		// a path that changed: mountChanged says so.
		if i >= len(lines) {
			return FileID{}, m.mountChanged(mt, true, errors.New("it printed no identity for this path"))
		}
		got, ok := parseIDLine(strings.TrimSpace(lines[i]))
		if !ok {
			return FileID{}, m.mountChanged(mt, true, errors.New("it printed something that is not an identity"))
		}
		return got, nil
	}, nil
}

// tableShown reads what reused box name shows at each checked mount from its
// mount table, read from outside the box (boxMountTables): nothing runs in it.
// The read first looks up the host path of every checked mount, where the
// docker daemon's kernel runs, so a bind that a lookup would detach (virtiofs in
// the box VM, a network filesystem: see readProcMountTables) is gone from the
// table before it is read. The mount table gives paths, not identities, so it
// returns the identity the check then compares, or the refusal:
//   - a mount with born (its record, LabelFileIDs): an entry at its in-box path
//     is born, because the agent cannot mount, so the bind docker made at
//     creation is still that entry, and a mount's root is never another file
//     (its path can read as deleted or moved, never as a new file). No entry is
//     mountDropped, as for a nested bind the kernel detached or moved. Its
//     device is not compared with born's: on btrfs a table's device and stat's
//     per-subvolume one differ. An in-place guard (a guard bound onto its own
//     path) must also be the bind of what the host has at that path
//     (hostShows, whose devices both come from mount tables), or it is
//     mountDropped: a bind whose file the kernel shows as deleted or moved, or
//     on another filesystem, no longer holds what the host has at that path.
//     Any other mount with born is taken on its entry and then compared with ID
//     (checkMountIDs), so its refusal stays the one it had.
//   - a mount without born (the workspace; a mount of a box made before the
//     record): its entry must be the bind of what the host has at its host path
//     now (hostShows), and then it is ID; no entry, or another one, is
//     mountChanged.
//
// A table that cannot be read, parsed or confirmed as the box's is a check that
// could not run, named on the first checked mount (mountChanged with the cause).
// A host path whose disk does not answer is mountHung.
func (m *Manager) tableShown(ctx context.Context, name string, checked []Mount) (func(int, Mount) (FileID, error), error) {
	// Only the host path is looked up. For a mount bound at its own path (the
	// workspace, an in-place guard, a context path, Desk's mounts) that is enough:
	// what revalidates a bind is a lookup of its source where the daemon runs:
	// the bind's root is the entry the source resolved to, and a lookup of the
	// source is what finds that entry stale and drops the binds made on it.
	// A ToolMount may be bound at another path, outside the workspace. Its mount
	// point is then in the box's own filesystem, so no change on the host drops
	// the bind: a replaced folder is found by the comparisons below and in
	// checkMountIDs, not by a missing entry.
	look := make([]string, len(checked))
	for i, mt := range checked {
		look[i] = mt.Host
	}
	host, box, err := m.boxMountTables(ctx, name, look)
	var hung *hungPathError
	if errors.As(err, &hung) {
		return nil, mountHung(checked, hung.path, hung.err)
	}
	if err != nil {
		return nil, m.mountChanged(checked[0], false, err)
	}
	return func(_ int, mt Mount) (FileID, error) {
		e, ok := visibleAt(box, mt.Box)
		inPlace := mt.kind == mountGuard && mt.Host == mt.Box
		switch {
		case mt.born != nil && !ok:
			return FileID{}, mountDropped(mt)
		case mt.born != nil && inPlace && !hostShows(host, e, mt.Host):
			return FileID{}, mountDropped(mt)
		case mt.born != nil:
			return *mt.born, nil
		case !ok || !hostShows(host, e, mt.Host):
			return FileID{}, m.mountChanged(mt, false, nil)
		}
		return *mt.ID, nil
	}, nil
}

// boxMountTables reads the mount table of running box name and the host's,
// where the docker daemon's kernel runs, and parses both (parseMountTable):
// docker names the box's first process (Client.InitProcess), Options.MountTables
// (macOS, in the VM) or procMountTables (this host) looks up each host path of
// look and then reads the tables, and the box's must name the box
// (tableNamesBox), so a pid taken by another process since is refused. Any
// failure is an error.
func (m *Manager) boxMountTables(ctx context.Context, name string, look []string) (host, box []mountEntry, err error) {
	pid, id, err := m.opts.Client.InitProcess(ctx, name)
	if err != nil {
		return nil, nil, fmt.Errorf("reading the box's first process: %w", err)
	}
	if pid <= 0 || !containerID(id) {
		return nil, nil, errors.New("docker gave no process or full id for the box")
	}
	read := m.opts.MountTables
	if read == nil {
		read = procMountTables
	}
	hb, bb, err := read(ctx, pid, look)
	if err != nil {
		return nil, nil, fmt.Errorf("reading the box's mount table: %w", err)
	}
	if host, err = parseMountTable(hb); err != nil {
		return nil, nil, fmt.Errorf("reading the host's mount table: %w", err)
	}
	if box, err = parseMountTable(bb); err != nil {
		return nil, nil, fmt.Errorf("reading the box's mount table: %w", err)
	}
	if err := tableNamesBox(box, id); err != nil {
		return nil, nil, err
	}
	return host, box, nil
}

// mountHung is the refusal of a start because a look at the host path p got no
// answer in time; p is that of one of ms. It wraps err, the ErrFolderNoAnswer of
// it, and says nothing about the box, which can stay.
func mountHung(ms []Mount, p string, err error) error {
	what, step := "folder "+p, tryAgainOnce
	for _, mt := range ms {
		switch {
		case mt.Host != p:
		case mt.kind == mountWorkspace:
			what = "workspace " + p
		case mt.kind == mountTool:
			what, step = toolMountName(mt), tryAgainFirst+unreadableToolsStep
		}
	}
	return fmt.Errorf("%w: %s: %w%s", ErrBoxUnavailable, what, err, andStep(err, step))
}

// sourcesAnswer refuses, as mountHung, when the disk of the host path of one of
// ms does not answer: called before a box is made of them, because docker would
// wait for that disk while opMu is held.
func sourcesAnswer(ms []Mount) error {
	paths := make([]string, len(ms))
	for i, mt := range ms {
		paths[i] = mt.Host
	}
	if p, err := ToolReads.NoAnswer(paths); err != nil {
		return mountHung(ms, p, err)
	}
	return nil
}

// droppedWhy is why a reused box is refused when a mount shows another file than
// the one its bind was made on, or none.
const droppedWhy = "it was replaced on the host since the box started, so the box no longer holds it read-only"

// mountDropped is mountChanged for a mount of a reused box that does not show
// the file its bind was made on (born): the bind is gone, and the box sees what
// the host has at that path now, through the writable workspace. ReplacedMsg is
// the whole text when set (Desk's); a guard is named as one, a tool folder has
// its own words (toolMountReplaced), and any other mount is named as a context
// path, in mountChanged's kinds of refusal.
func mountDropped(mt Mount) error {
	switch {
	case mt.ReplacedMsg != "":
		return &ctxMountError{ctxPathError{msg: mt.ReplacedMsg}}
	case mt.kind == mountGuard:
		return &wsMountError{msg: "guard " + mt.Host + ": " + droppedWhy + "; refusing"}
	case mt.kind == mountTool:
		return toolMountReplaced(mt)
	}
	return ctxMountChanged(mt.Host, droppedWhy)
}

// skipGuard is true for a guard mount with no born when guards is not set, which
// ensure does for a box that was checked when it started: one this spawn
// created, and one created by a build that checks (LabelIdentity). A guard is
// never compared with the host's identity on reuse: an editor that saves
// CLAUDE.md by rename gives the host's file another identity, and refusing the
// next session for that would refuse every session after any such save. A
// reused box that recorded its guards (LabelFileIDs) has them compared with born
// instead, which a save by rename does refuse while the box has sessions,
// because on Linux it drops the guard's bind (#400). The workspace directory is
// not replaced by normal work, so it is compared every time. A box never checked
// (an older build's, or one whose refusal could not remove it) has its guards
// compared once.
func skipGuard(mt Mount, guards bool) bool {
	return mt.kind == mountGuard && !guards && mt.born == nil
}

// wsHostFilesHint ends the refusal of a workspace that a box created by this
// spawn does not show as the checked folder: one such refusal is a race, but one
// for every folder means docker does not see the host's files as they are, which
// docs/INSTALL.md lists as a requirement (and `culibox doctor` reports, #119, in
// its "docker host files" row). Only where the boxes run in the host's own
// docker (no VM hook, Options.VMIDs): with a hook they run in CuliBox's own VM
// and that requirement does not apply.
const wsHostFilesHint = "If this repeats for every folder, CuliBox's docker does not see host files as they are " +
	"(for example Docker Desktop for Linux or a remote docker host); run `culibox doctor` to check, and see Requirements at https://github.com/culiops/culibox/blob/main/docs/INSTALL.md#requirements."

// mountChanged is the refusal for a mount the in-box check did not confirm: the
// workspace (and a guard of it) is a mount-changed refusal of the workspace,
// anything else is a context-path one. The text matches what was found.
// checkErr is why the check could not run (the exec failed, or its answer is
// missing or is no identity; for a reused box, its mount table could not be
// read, parsed or confirmed as its own), and then nothing is claimed to have
// changed. With
// no checkErr the identity differs: created says the box is this spawn's, so the
// mount changed while it started, and otherwise the box was reused and its mount
// was replaced since it started. A workspace that differs in a box this spawn
// created, with no VM hook, also carries wsHostFilesHint. A guard is named as one, and as a file or
// folder, because it is not the workspace. A tool folder that differs has one
// text for both kinds of box (toolMountReplaced).
func (m *Manager) mountChanged(mt Mount, created bool, checkErr error) error {
	var what, verdict string
	switch mt.kind {
	case mountWorkspace:
		what, verdict = "workspace", "the mounted folder is not the one that was checked"
	case mountGuard:
		what, verdict = "guard", "the mounted file or folder is not the one that was checked"
	default:
		what, verdict = "context_paths", "the mounted path is not the checked one"
	}
	var why string
	switch {
	case checkErr != nil:
		why = fmt.Sprintf("the in-box check could not run (%v)", checkErr)
	case created:
		why = verdict + " (it changed while the box started)"
	default:
		why = verdict + " (it was replaced since the box started)"
	}
	if mt.kind == mountExtra && mt.ReplacedMsg != "" && checkErr == nil && !created {
		return &ctxMountError{ctxPathError{msg: mt.ReplacedMsg}}
	}
	if mt.kind == mountTool {
		if checkErr == nil {
			return toolMountReplaced(mt)
		}
		return &ctxMountError{ctxPathError{msg: mt.Host + ": " + why + "; refusing"}}
	}
	if mt.kind == mountWorkspace || mt.kind == mountGuard {
		msg := what + " " + mt.Host + ": " + why + "; refusing"
		if mt.kind == mountWorkspace && created && checkErr == nil && m.opts.VMIDs == nil {
			msg += ". " + wsHostFilesHint
		}
		return &wsMountError{msg: msg}
	}
	return ctxMountChanged(mt.Host, why)
}

// ctxIdentityFailed is the refusal when the box VM could not give the identity
// of the context and tool mounts that what names: the same ErrContextMountChanged family, so
// the session and web layers show it like the other context refusals. The
// reason is the VM read's own error: fixed messages that name a position, never
// a path, saying whether a path is a symlink, is missing or the VM did not
// answer (plus, when the exec itself failed, the first line colima printed,
// passed through as it came). The refusal names every path of the batch: the
// VM read them together.
func ctxIdentityFailed(what string, err error) error {
	return &ctxMountError{ctxPathError{msg: what +
		": the box VM could not confirm the path (" + err.Error() + "); refusing"}}
}

// identityFailed is the refusal when the box VM could not give the identity of
// the mounts ms (the batch it was asked about). A batch of context mounts alone
// is ctxIdentityFailed. One with the workspace (or a guard of it) in it names the
// workspace, is ErrWorkspaceMountChanged and ErrBoxUnavailable, and, when
// context mounts were read with it, names them too and is also the context
// refusal (ErrContextMountChanged, ErrUnboxableWorkspace): the VM read them
// together, so the failure cannot be told apart. Tool mounts are the same kind
// of refusal as context mounts, each named as what it is (toolMountName).
func identityFailed(ms []Mount, err error) error {
	var wsPath string
	var ctx, tools []string
	for _, mt := range ms {
		switch {
		case mt.kind == mountWorkspace:
			wsPath = mt.Host
		case mt.kind == mountGuard:
			if wsPath == "" {
				wsPath = mt.Host
			}
		case mt.kind == mountTool:
			tools = append(tools, toolMountName(mt))
		default:
			ctx = append(ctx, mt.Host)
		}
	}
	names := tools
	if len(ctx) > 0 {
		names = append([]string{"context_paths " + strings.Join(ctx, ", ")}, tools...)
	}
	others := strings.Join(names, " and ")
	if wsPath == "" {
		return ctxIdentityFailed(others, err)
	}
	msg := "the box VM could not confirm workspace " + wsPath
	var also []error
	if others != "" {
		msg += " and " + others
		also = []error{ErrContextMountChanged, ErrUnboxableWorkspace}
	}
	return &wsMountError{msg: msg + " (" + err.Error() + "); refusing", also: also}
}

// fillVMIDs gives every CheckID mount that has no ID its identity from
// Options.VMIDs, and returns ms with those IDs set (a copy; the caller's slice
// is never written to). Mounts that already carry an ID, mounts that are not
// CheckID, the guards when guards is not set (skipGuard), and a guard with born
// (compared with born alone, see checkMountIDs) are
// not asked about. It is one VMIDs call for all of them, and none when there is
// nothing to ask or no hook (Linux records the identity on the host), so it can
// run again for the same spawn at no cost. Fail closed: an error or a wrong
// count refuses the spawn. Caller holds opMu.
func (m *Manager) fillVMIDs(ctx context.Context, ms []Mount, guards bool) ([]Mount, error) {
	if m.opts.VMIDs == nil {
		return ms, nil
	}
	var at []int
	var asked []Mount
	var paths []string
	for i, mt := range ms {
		if mt.CheckID && mt.ID == nil && !skipGuard(mt, guards) && !(mt.kind == mountGuard && mt.born != nil) {
			at = append(at, i)
			asked = append(asked, mt)
			paths = append(paths, mt.Host)
		}
	}
	if len(at) == 0 {
		return ms, nil
	}
	ids, err := m.opts.VMIDs(ctx, paths)
	if err == nil && len(ids) != len(paths) {
		err = fmt.Errorf("got %d identities for %d paths", len(ids), len(paths))
	}
	if err != nil {
		return nil, identityFailed(asked, err)
	}
	out := slices.Clone(ms)
	for k, i := range at {
		id := ids[k]
		out[i].ID = &id
	}
	return out, nil
}

// vmView is ms as the box's identity check sees it. With a VM hook (macOS) the
// identity of a guard is the VM's to read, never the host's inode, which is not
// the one the box shows (Options.VMIDs): it returns a copy with the ID cleared on
// every guard. Without the hook it is ms itself.
func (m *Manager) vmView(ms []Mount) []Mount {
	if m.opts.VMIDs == nil {
		return ms
	}
	out := slices.Clone(ms)
	for i := range out {
		if out[i].kind == mountGuard {
			out[i].ID = nil
		}
	}
	return out
}

// withWorkspace is the batch of the workspace mount and the extra mounts, the
// workspace first. A new slice: the caller's is never written to.
func withWorkspace(wsm Mount, extraRO []Mount) []Mount {
	return append([]Mount{wsm}, extraRO...)
}

// fillMountIDs is fillVMIDs over the workspace mount and extraRO as one batch,
// so the VM is asked once, the workspace first, and gives both back.
func (m *Manager) fillMountIDs(ctx context.Context, wsm Mount, extraRO []Mount, guards bool) (Mount, []Mount, error) {
	all, err := m.fillVMIDs(ctx, withWorkspace(wsm, extraRO), guards)
	if err != nil {
		return wsm, extraRO, err
	}
	return all[0], all[1:], nil
}

// refuseMountChanged handles a box that failed checkMountIDs. A box this spawn
// created, or one no session of this process uses, is removed: nothing runs in
// it, and it must not be reused with the wrong mount. A box other sessions run
// in is kept (removing it would kill them) and the refusal says how to get it
// recreated; every later spawn into it is checked, and refused, again. A box
// that could not be removed is remembered (mismatched): it is never reused as it
// is, whatever the next spawn's checks would skip for a box that started well
// (see removeMismatched). Caller holds opMu.
func (m *Manager) refuseMountChanged(ctx context.Context, name string, created bool, cerr error) error {
	m.mu.Lock()
	live := m.active[name]
	m.mu.Unlock()
	if !created && live > 0 {
		return &LiveSessionsError{Box: name, N: live, cause: cerr,
			Msg: fmt.Sprintf("(box %s still runs %d session(s) and is kept; end them so the box is recreated, then spawn again)", name, live)}
	}
	m.unverify(name)
	if err := m.opts.Client.Stop(ctx, name); err != nil {
		cerr = fmt.Errorf("%w (box %s could not be removed: %v; every spawn into it is checked again)", cerr, name, err)
		m.markMismatched(name)
	} else {
		m.boxGone(name)
		if !created {
			// A reused idle box: the user did not just create it, so say it is gone.
			// Nothing ran in it for this spawn, so Wrap starts a fresh one (staleBoxRemoved).
			cerr = staleBoxRemoved{fmt.Errorf("%w; the box was removed, spawn again", cerr)}
		}
	}
	m.rearmIfIdle(name)
	return cerr
}

// staleBoxRemoved is the refusal of a box an earlier spawn left running, that no
// session of this process used and that was removed because a mount did not
// pass checkMountIDs: typically a workspace folder moved aside and made again
// while the box idled (a private copy started over, docs/CLONE-MODE.md). Wrap
// answers it with one more ensure, which runs every check again on the box it
// then has; only a box that passes them runs the agent. Its text and every
// errors.Is answer are the wrapped refusal's.
type staleBoxRemoved struct{ error }

func (e staleBoxRemoved) Unwrap() error { return e.error }

// CheckContextPath is CheckContextPathID without the identity, for the callers
// that only need the verdict.
func CheckContextPath(p, home string, protected []ProtectedDir, view *ShareView) error {
	_, err := CheckContextPathID(p, home, protected, view)
	return err
}

// CheckContextPathID refuses a context path the box could not mount safely or at
// all, and returns the identity of the leaf it checked, for Mount.ID (nil off
// Linux: a Mac inode number is not the one the box sees, so there the box layer
// reads the identity inside the VM instead, see Options.VMIDs). The identity
// comes from a walk that follows no symlink in any component (leafID), so a
// component swapped after the check makes docker mount something with another
// identity. p is absolute and clean (config validation has seen it). No component of
// p may be a symlink: the mount follows links on the host, so a link swapped
// after this check would expose a different path than the one the user chose.
// The leaf must exist and be a directory or a regular file. home is the user's
// home directory, protected the directories a box must not touch, and view
// the box VM's share list (nil when there is no VM).
func CheckContextPathID(p, home string, protected []ProtectedDir, view *ShareView) (*FileID, error) {
	if !filepath.IsAbs(p) {
		return nil, ctxPathRefuse("", p, "must be an absolute path")
	}
	if filepath.Clean(p) != p {
		return nil, ctxPathRefuse("", p, "must be a clean path (no . or .. components, no repeated or trailing slash)")
	}
	cur := string(filepath.Separator)
	var info fs.FileInfo
	for _, part := range strings.Split(strings.Trim(p, string(filepath.Separator)), string(filepath.Separator)) {
		if part == "" {
			continue
		}
		cur = filepath.Join(cur, part)
		var err error
		if info, err = os.Lstat(cur); err != nil {
			if os.IsNotExist(err) {
				return nil, ctxPathRefuse(PathGone, p, "does not exist")
			}
			return nil, ctxPathRefuse(PathUnreadable, p, "cannot be read (%v)", err)
		}
		if info.Mode()&fs.ModeSymlink != 0 {
			return nil, ctxPathRefuse(PathLink, p, "%s is a symlink; list the real path", cur)
		}
	}
	if info == nil { // p is the filesystem root
		var err error
		if info, err = os.Lstat(p); err != nil {
			return nil, ctxPathRefuse(PathUnreadable, p, "cannot be read (%v)", err)
		}
	}
	if !info.IsDir() && !info.Mode().IsRegular() {
		return nil, ctxPathRefuse(PathNotFolder, p, "must be a directory or a regular file")
	}
	// The identity, straight after the walk above and before the slower checks
	// below: a second, fd-based walk, because the Lstat walk is a series of
	// separate lookups a parent swap can slip between.
	id, err := leafID(p)
	if err != nil {
		return nil, err
	}
	if reason := MountUnsafe(p); reason != "" {
		return nil, ctxPathRefuse(PathBadChar, p, "%s", reason)
	}
	dirs := ReadOnlyUse(protected)
	if home != "" {
		real := ResolveHome(home)
		if reason := homeReason(p, real); reason != "" {
			rule := PathHoldsHome
			if p == filepath.Clean(real) {
				rule = PathHome
			}
			return nil, ctxPathRefuse(rule, p, "%s", reason)
		}
		// The same folders again below, by what the disk says of them.
		byName := []ProtectedDir{homeProtected(home)}
		for _, name := range hostSocketDirs {
			d := filepath.Join(real, name)
			if pathWithin(p, d, runtime.GOOS == "darwin") {
				return nil, ctxPathRefuse(PathHostSecrets, p, "inside %s, which holds host sockets or credentials", d)
			}
			byName = append(byName, ProtectedDir{Path: d, What: "the folder", Why: "holds host sockets or credentials", Inside: true, rule: PathHostSecrets})
		}
		dirs = append(byName, dirs...)
	}
	if hit := findProtected(resolveExisting(p), dirs, runtime.GOOS == "darwin", ReadHostMounts); hit.reason != "" {
		rule := cmp.Or(hit.dir.rule, PathProtected)
		if rule == PathHome && hit.how == "it contains" {
			rule = PathHoldsHome
		}
		reason := hit.reason
		if hit.dir.ContextHint != "" {
			reason += "; " + hit.dir.ContextHint
		}
		return nil, ctxPathRefuse(rule, p, "%s", reason)
	}
	if view != nil {
		// A context path is mounted read-only: a read-only share suffices.
		if err := view.Check(p, false); err != nil {
			return nil, ctxPathRefuse("", p, "%s", err.Error())
		}
	}
	if info.IsDir() {
		ipc, err := findSocketOrPipe(p)
		if err != nil {
			return nil, err
		}
		if ipc != "" {
			return nil, ctxPathRefuse(PathIPC, p, "contains a unix socket or named pipe (%s); a read-only mount does not stop the box "+
				"from connecting to it or writing into it", ipc)
		}
	}
	return id, nil
}

// hostSocketDirs are directories under home that hold the sockets or keys of
// host services (the docker, colima and lima daemons, ssh keys and agent).
var hostSocketDirs = []string{".colima", ".lima", ".docker", ".ssh"}

// HostSocketDirs returns hostSocketDirs joined to home: the host directories a
// bundled file must never be read from.
func HostSocketDirs(home string) []string {
	out := make([]string, 0, len(hostSocketDirs))
	for _, d := range hostSocketDirs {
		out = append(out, filepath.Join(home, d))
	}
	return out
}

// socketScanMaxEntries bounds findSocketOrPipe's walk. A tree bigger than this
// is refused, not allowed unscanned: a socket anywhere in it would go unseen. A
// var so a test can lower it.
var socketScanMaxEntries = 20000

// findSocketOrPipe returns the first unix socket or named pipe under dir (any
// depth, symlinks not followed), or "". The kernel's read-only check covers
// regular files, directories and symlinks only: a read-only bind mount stops
// neither connect() on a socket nor a write into a FIFO. A socket in a context
// path lets the box drive the host service behind it (a docker socket is root
// on the host), a FIFO lets it feed whatever host process reads it. It fails
// closed: a tree over the entry cap or a directory it cannot read is an error,
// because either could hide one. err is a ready context_paths refusal for p.
func findSocketOrPipe(p string) (found string, err error) {
	visited := 0
	_ = filepath.WalkDir(p, func(path string, d fs.DirEntry, werr error) error {
		if werr != nil {
			sub := path
			if rel, rerr := filepath.Rel(p, path); rerr == nil && rel != "." {
				sub = rel
			}
			err = ctxPathRefuse(PathUnreadable, p, "cannot read %s to scan for unix sockets and named pipes", sub)
			return fs.SkipAll
		}
		if visited >= socketScanMaxEntries {
			err = ctxPathRefuse(PathTooLarge, p, "too large to scan for unix sockets and named pipes (over %d entries); list narrower subdirectories", socketScanMaxEntries)
			return fs.SkipAll
		}
		visited++
		if d.Type()&(fs.ModeSocket|fs.ModeNamedPipe) != 0 {
			found = path
			return fs.SkipAll
		}
		return nil
	})
	return found, err
}

const (
	secretScanMaxEntries = 5000 // files and directories visited
	secretScanMaxDepth   = 2    // a file directly in dir is depth 1
	secretScanMaxResults = 20
)

// SecretFilePatterns are base-name globs that look like a secret or config
// file. internal/config (which imports this package) warns on the same set.
var SecretFilePatterns = []string{
	".env*", "*.pem", "*.key", "config*.json", "id_*", "*.tfstate", "*.tfstate.*",
	"credentials*", "*.tfvars", ".netrc", ".npmrc", ".git-credentials", "auth.json",
	"*.p12", "*.pfx", "kubeconfig",
}

// SecretFiles lists, relative to dir, regular files whose names look like a
// secret, so the user is told before a box can read them. The scan is bounded:
// two levels deep, 5000 entries, 20 results. It skips .git directories and
// symlinks, and an unreadable entry is skipped, not reported.
func SecretFiles(dir string) []string {
	var found []string
	visited := 0
	_ = filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			if d != nil && d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		rel, rerr := filepath.Rel(dir, p)
		if rerr != nil || rel == "." {
			return nil
		}
		if visited >= secretScanMaxEntries {
			return fs.SkipAll
		}
		visited++
		depth := strings.Count(rel, string(filepath.Separator)) + 1
		switch {
		case d.Type()&fs.ModeSymlink != 0:
		case d.IsDir():
			if d.Name() == ".git" || depth >= secretScanMaxDepth {
				return fs.SkipDir
			}
		case d.Type().IsRegular() && looksSecret(d.Name()):
			found = append(found, rel)
			if len(found) >= secretScanMaxResults {
				return fs.SkipAll
			}
		}
		return nil
	})
	return found
}

// LooksSecret reports whether a base name matches SecretFilePatterns.
func LooksSecret(name string) bool { return looksSecret(name) }

func looksSecret(name string) bool {
	for _, pat := range SecretFilePatterns {
		if ok, _ := filepath.Match(pat, name); ok {
			return true
		}
	}
	return false
}

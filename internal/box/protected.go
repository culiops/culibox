package box

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"

	"github.com/culiops/culibox/internal/wsroots"
)

// ProtectedDir is a host directory a boxed workspace must not be, contain or
// sit inside: the box's workspace is a writable mount, and each of these holds
// something that runs code on the host or in the VM once rewritten.
//
// A workspace that IS or CONTAINS a protected directory is always refused. One
// INSIDE it is refused only when Inside is set: the data root's sensitive files
// sit deep in it, while a config or profiles directory's file sits directly in
// it, out of reach of a box mounted below it (and refusing "inside" there would
// make all of $HOME unboxable when profiles.json sits directly in $HOME).
type ProtectedDir struct {
	Path   string // as configured; compared both as spelled and resolved
	What   string // e.g. "agent-box's data directory"
	Why    string // what a box could do there, e.g. "holds the box VM's controls"
	Inside bool   // also refuse a workspace below Path

	// WriteOnly marks a directory that matters only to a use that can WRITE
	// there (a program CuliBox runs: a box that cannot write it cannot replace
	// it). Workspaces and read & write VM shares are refused; read-only binds
	// (context paths, clone sources) and read-only VM shares are not. See
	// ReadOnlyUse and vmshares.CheckMode.
	WriteOnly bool

	// Strict refuses every workspace while Path cannot be compared with it: Path
	// cannot be read, or the disk contradicts the mount table. Without it what the
	// two paths say decides then.
	Strict bool

	// OwnFiles leaves out what is mounted in Path from elsewhere: a project that is
	// also shown at /usr/src/app is no system folder.
	OwnFiles bool

	// UnreadStep, when set, ends the refusal of a workspace that could not be
	// compared because Path cannot be read: such a directory refuses every one.
	UnreadStep string

	// ContextHint, when set, is appended to a context_paths refusal that names
	// this directory (never to a workspace refusal): where to go instead.
	ContextHint string

	rule PathRefusal // of a context_paths refusal; "" is PathProtected
}

// DataDirProtected is the data root: the box VM's colima.yaml (its provision
// script runs as root in the VM), lima's SSH key for the VM user, and by
// default the config and profiles.
func DataDirProtected(p string) ProtectedDir {
	return ProtectedDir{Path: p, What: "CuliBox's data directory",
		Why:    "holds the box VM's controls, its SSH key and, by default, CuliBox's config and profiles",
		Inside: true}
}

// ConfigDirProtected is a directory agent-box reads its config file from. The
// config names the binaries agent-box runs (docker_bin, colima_bin, agents).
func ConfigDirProtected(p string) ProtectedDir {
	return ProtectedDir{Path: p, What: "CuliBox's config directory",
		Why: "holds the config that names the binaries CuliBox runs"}
}

// ProfilesDirProtected is the directory of profiles.json, which names the
// binaries sessions run and their tier.
func ProfilesDirProtected(p string) ProtectedDir {
	return ProtectedDir{Path: p, What: "CuliBox's profiles directory",
		Why: "holds the profiles that name the binaries sessions run and whether they are contained"}
}

// ProgramDirProtected is a directory holding a program CuliBox runs (docker,
// colima, limactl, its own binary). A box that could write there could replace
// the program, and CuliBox would run the replacement on the host. Only a
// directory that is or holds it is refused, not one inside it: /opt/homebrew
// is refused, /opt/homebrew/share is not. And only for a use that can write
// (WriteOnly): a read-only bind or share of it is fine.
func ProgramDirProtected(p string) ProtectedDir {
	return ProtectedDir{Path: p, What: "a program CuliBox runs",
		Why:       "a box that could write there could replace the program, and CuliBox would run it on the host",
		WriteOnly: true}
}

// ToolsDirProtected is a program folder of the Library (#437): other boxes run
// its programs by name, so a box that could write there would run code in them.
// Inside is set: the files a program calls sit in subdirectories too. WriteOnly,
// because a box that can only read the folder changes nothing in it.
func ToolsDirProtected(p string) ProtectedDir {
	return ProtectedDir{Path: p, What: "a " + ToolFolderKind + " in the library",
		Why:       "holds programs your boxes run, so no box may write there; to work in it, remove it from the Library first",
		Inside:    true,
		WriteOnly: true,
		Strict:    true,

		UnreadStep: unreadableToolsStep}
}

// unreadableToolsStep ends a refusal over a program folder that cannot be read.
const unreadableToolsStep = "make that folder readable or remove it from the Library"

// ReadOnlyUse is dirs without the WriteOnly ones: the list for a path a box
// only ever reads (a context path, a clone's original and its share sources).
func ReadOnlyUse(dirs []ProtectedDir) []ProtectedDir {
	var out []ProtectedDir
	for _, d := range dirs {
		if !d.WriteOnly {
			out = append(out, d)
		}
	}
	return out
}

// PersonalConfigDirProtected is the default account's config dir (~/.claude).
// Its settings.json hooks and hook scripts run on the host in every host-tier
// session, and inheriting agent accounts copy that settings.json. Inside is
// set: the scripts a hook names sit in subdirectories.
func PersonalConfigDirProtected(p string) ProtectedDir {
	return ProtectedDir{Path: p, What: "the personal config directory",
		Why:         "holds the hooks, scripts and settings that host sessions and inheriting accounts run",
		Inside:      true,
		ContextHint: "to give the box files your CLAUDE.md imports, use imports (on by default)"}
}

// HostFolders is the folders of this machine that no box gets: the user's home
// ("" for none) and the system and credential folders of wsroots. homeReason and
// wsroots.Refusal refuse them by their paths, in words of their own; as this list
// they are also found under another name.
func HostFolders(home string) []ProtectedDir {
	var out []ProtectedDir
	if home != "" {
		out = append(out, homeProtected(home))
	}
	for _, f := range wsroots.Folders(home) {
		d := ProtectedDir{Path: f.Path, What: "a system folder", Why: "belongs to this machine", Inside: f.Inside, OwnFiles: true}
		if f.Credentials {
			d = credentialsProtected(f.Path)
		}
		out = append(out, d)
	}
	return out
}

func homeProtected(home string) ProtectedDir {
	return ProtectedDir{Path: home, What: "your home directory", Why: "holds your credentials and all your files",
		OwnFiles: true, rule: PathHome}
}

func credentialsProtected(p string) ProtectedDir {
	return ProtectedDir{Path: p, What: "one of your credential folders", Why: "holds keys or sign-ins", Inside: true}
}

// HostFolderRefusal is what wsroots.Refusal cannot say by the paths (its
// Env.OnDisk): why abs, which is absolute and resolved, is, holds or lies in a
// folder of HostFolders or CuliBox's data directory ("" for none), or "".
func HostFolderRefusal(abs, home, dataDir string) string {
	dirs := HostFolders(home)
	if dataDir != "" {
		dirs = append(dirs, DataDirProtected(dataDir))
	}
	return protectedOverlapResolved(abs, dirs)
}

// DedupeProtected drops later entries that name an earlier entry's directory
// (same spelling and same resolved path), so one directory is reported once,
// under its first meaning. An entry that refuses more (Inside) is never
// dropped in favour of one that refuses less. One whose disk does not answer goes
// by its path as spelled.
func DedupeProtected(dirs []ProtectedDir) []ProtectedDir {
	var out []ProtectedDir
	seen := map[string]bool{}
	resolved := make([]string, len(dirs))
	var wg sync.WaitGroup // together, so a disk that does not answer costs one time limit
	for i, d := range dirs {
		if d.Path != "" && !d.Strict {
			wg.Go(func() {
				resolved[i], _ = lookInTime(ToolReads, d.Path, func() (string, error) { return resolveExisting(d.Path), nil })
			})
		}
	}
	wg.Wait()
	for i, d := range dirs {
		if d.Path == "" {
			continue
		}
		key := filepath.Clean(d.Path) + "\x00"
		if d.Strict {
			key += "\x00strict" // by its path alone, never dropped for one that is not
		} else {
			key += resolved[i]
		}
		if d.WriteOnly {
			key += "\x00write" // never hides (or is hidden by) an entry that refuses every use
		}
		if runtime.GOOS == "darwin" {
			key = strings.ToLower(key)
		}
		if (d.Inside && seen[key+"\x00inside"]) || (!d.Inside && seen[key]) {
			continue
		}
		seen[key] = true
		if d.Inside {
			seen[key+"\x00inside"] = true
		}
		out = append(out, d)
	}
	return out
}

// FileDirs is the directory of file and of every hop of its symlink chain,
// ending at the target's. agent-box reads such a file through its links, so a
// box that could write any of these directories could swap a link or rewrite
// the content. A missing file gives its own directory only.
//
// The result is a UNION of three views, deduplicated in order. Dropping any
// one reopened a hole in an earlier attempt, so none is a fallback for another:
//
//  1. the hops as SPELLED: a relative target joined onto the link's own
//     directory as text (where a link can be swapped from a parent as written);
//  2. the hops as the KERNEL walks them (walkChain): every component resolved
//     one at a time, the real parent of each link followed (directory links
//     too) and of each hop's final name, a relative target taken from that
//     REAL directory, ".." applied to the resolved prefix, never lexically;
//  3. where the chain breaks, the real directory in which the missing part
//     would be created, found by following dangling links too.
func FileDirs(file string) []string {
	p, err := filepath.Abs(file)
	if err != nil {
		return nil
	}
	out := []string{filepath.Dir(p)}
	for hop := 0; hop < 40; hop++ {
		fi, err := os.Lstat(p)
		if err != nil || fi.Mode()&os.ModeSymlink == 0 {
			break
		}
		t, err := os.Readlink(p)
		if err != nil {
			break
		}
		if !filepath.IsAbs(t) {
			t = filepath.Join(filepath.Dir(p), t)
		}
		p = filepath.Clean(t)
		out = append(out, filepath.Dir(p))
	}
	// A directory component can be a link too; the resolved file settles where
	// the content really is.
	if real, err := filepath.EvalSymlinks(file); err == nil {
		if r, err := filepath.Abs(real); err == nil {
			out = append(out, filepath.Dir(r))
		}
	}
	out = append(out, kernelWalkDirs(file)...)
	var uniq []string
	for _, d := range out {
		if !slices.Contains(uniq, d) {
			uniq = append(uniq, d)
		}
	}
	return uniq
}

// kernelWalkDirs is views 2 and 3 of FileDirs: the directories walkChain
// records for file, taken from the raw (never cleaned) path.
func kernelWalkDirs(file string) []string {
	raw := file
	if !filepath.IsAbs(raw) {
		wd, err := os.Getwd()
		if err != nil {
			return nil
		}
		raw = wd + string(filepath.Separator) + raw
	}
	dirs, _ := walkChain(raw)
	return dirs
}

// maxLinks caps the symlinks one walk follows, like the kernel's ELOOP limit.
const maxLinks = 40

// walkChain resolves raw one component at a time, as the kernel does, and
// returns the real directories a box could write to change what it reaches:
//
//   - the real parent of every symlink it follows, directory links included
//     (that is where the link can be swapped);
//   - the real parent of the final name of the path and of each spliced link
//     target (where the file or the next link lives);
//   - when a component is missing after a link was followed, or a directory
//     component is missing at all, the real directory it would be created in
//     (a dangling link does not end the chain: creating its target completes
//     it). A plain missing final file with no link adds nothing: its spelled
//     directory is already protected.
//
// ".." applies to the already-resolved directory, never lexically. end is the
// real path reached, or the real directory the first missing component would
// be created in. A loop of more than maxLinks links, or an unreadable
// component, records the directory reached and stops, which fails closed.
func walkChain(raw string) (dirs []string, end string) {
	sep := string(filepath.Separator)
	split := func(p string) []string {
		var c []string
		for _, n := range strings.Split(p, sep) {
			if n != "" && n != "." {
				c = append(c, n)
			}
		}
		return c
	}
	resolved := sep
	queue := split(raw)
	links := 0
	for len(queue) > 0 {
		name := queue[0]
		queue = queue[1:]
		if name == ".." {
			resolved = filepath.Dir(resolved)
			continue
		}
		last := len(queue) == 0
		cand := filepath.Join(resolved, name)
		fi, err := os.Lstat(cand)
		switch {
		case err != nil:
			if !os.IsNotExist(err) || !last || links > 0 {
				dirs = append(dirs, resolved)
			}
			return dirs, resolved
		case fi.Mode()&os.ModeSymlink != 0:
			links++
			dirs = append(dirs, resolved)
			t, err := os.Readlink(cand)
			if links > maxLinks || err != nil {
				return dirs, resolved
			}
			if filepath.IsAbs(t) {
				resolved = sep
			}
			queue = append(split(t), queue...)
		default:
			if last {
				dirs = append(dirs, resolved)
			}
			resolved = cand
		}
	}
	return dirs, resolved
}

// deepestExisting follows p link by link and returns where it ends: its real
// path, or the real directory in which its first missing component would be
// created.
func deepestExisting(p string) string {
	_, end := walkChain(p)
	return end
}

// ProtectedOverlap reports why workspace cannot be boxed because it is,
// contains or sits inside one of dirs, or "" when it overlaps none. On macOS
// the comparison ignores case: APFS does, so /Users/a/AB is /Users/a/ab.
// The box manager and the web layer both call it, so they cannot drift.
func ProtectedOverlap(workspace string, dirs []ProtectedDir) string {
	return protectedOverlap(workspace, dirs, runtime.GOOS == "darwin")
}

// ProtectedOverlapWith is ProtectedOverlap with the caller's reader of the mount
// table, for one that asks about many workspaces at once. It is called only when
// the paths alone refuse nothing.
func ProtectedOverlapWith(workspace string, dirs []ProtectedDir, mounts func() (HostMounts, error)) string {
	reason, _ := protectedOverlapHintAt(resolveExisting(workspace), dirs, runtime.GOOS == "darwin", mounts)
	return reason
}

// ProtectedOverlapHint is ProtectedOverlap for a context_paths entry: it also
// returns the matched directory's ContextHint ("" when it has none), so the
// refusal can say where to go instead. A workspace refusal does not use it.
func ProtectedOverlapHint(p string, dirs []ProtectedDir) (reason, hint string) {
	return protectedOverlapHint(p, dirs, runtime.GOOS == "darwin")
}

func protectedOverlap(workspace string, dirs []ProtectedDir, fold bool) string {
	reason, _ := protectedOverlapHint(workspace, dirs, fold)
	return reason
}

func protectedOverlapHint(workspace string, dirs []ProtectedDir, fold bool) (string, string) {
	return protectedOverlapHintAt(resolveExisting(workspace), dirs, fold, ReadHostMounts)
}

// SpelledOverlap is ProtectedOverlap by the protected paths as written: they are
// not resolved, though resolving the workspace reads a protected directory's disk
// when the workspace is at or inside it. A protected directory reached through its
// own link or a bind mount passes here and is refused at the box start. For a
// refusal before something is written.
func SpelledOverlap(workspace string, dirs []ProtectedDir) string {
	ws := resolveExisting(workspace)
	for _, d := range dirs {
		abs, err := filepath.Abs(d.Path)
		if d.Path == "" || err != nil {
			continue
		}
		if why := spelledOverlap(ws, d, []string{abs}, runtime.GOOS == "darwin"); why != "" {
			return why
		}
	}
	return ""
}

// protectedOverlapResolved is ProtectedOverlap for a workspace the caller has
// already resolved (see resolveWorkspace): ws is compared as given and is not
// resolved again, so the answer is about the very path the caller goes on to
// name, guard and mount. Called with an unresolved path it would compare the
// spelling, not the directory; ProtectedOverlap is the one that resolves.
func protectedOverlapResolved(ws string, dirs []ProtectedDir) string {
	reason, _ := protectedOverlapHintAt(ws, dirs, runtime.GOOS == "darwin", ReadHostMounts)
	return reason
}

// protectedOverlapHintAt is protectedOverlapHint for a ws that is already
// absolute and resolved.
func protectedOverlapHintAt(ws string, dirs []ProtectedDir, fold bool, mounts func() (HostMounts, error)) (string, string) {
	hit := findProtected(ws, dirs, fold, mounts)
	return hit.reason, hit.dir.ContextHint
}

// protectedHit is a protected directory that refuses a workspace: how the two lie
// ("it is", "it is inside", "it contains"; "" when that cannot be told) and the
// refusal. The zero value refuses nothing.
type protectedHit struct {
	dir         ProtectedDir
	how, reason string
}

// findProtected is the first of dirs that ws, which is absolute and resolved,
// overlaps. The directories themselves are resolved here: they are configuration,
// not the workspace. Their paths as spelled come first. What only the disk says is
// asked when all of those are apart: where links lead, what a bind mount shows
// (the mount table, read once) and whether two names are one folder.
//
// The disk is looked at with a time limit (ToolReads), all of dirs together, so
// the ones that do not answer cost one. No answer in time is a refusal, for a
// directory as for ws: a box must not start on a guess, and a check that waited
// would not have let it start either.
func findProtected(ws string, dirs []ProtectedDir, fold bool, mounts func() (HostMounts, error)) protectedHit {
	var ask []ProtectedDir
	for _, d := range dirs {
		abs, err := filepath.Abs(d.Path)
		if d.Path == "" || err != nil {
			continue
		}
		if hit := spelledHit(ws, d, []string{abs}, fold); hit.reason != "" {
			return hit
		}
		ask = append(ask, d)
	}
	if len(ask) == 0 {
		return protectedHit{}
	}
	// The workspace is read once and by itself. In a directory's look its disk
	// would be taken for the directory's, and hold up every other workspace.
	wsd, werr := lookInTime(ToolReads, ws, func() (diskPath, error) { return readFolderIDs(ws) })
	if errors.Is(werr, ErrFolderNoAnswer) {
		d := ask[0]
		if errors.Is(werr, errFolderBusy) {
			return protectedHit{d, "", "CuliBox cannot compare " + ws + " with " + d.What + " (" + d.Path + "): " + folderBusy}
		}
		return protectedHit{d, "", "the disk " + ws + " is on does not answer, so CuliBox cannot tell whether it shows " + d.What + " (" + d.Path + "); " + tryAgainOnce}
	}
	hm, merr := mounts()
	type overlap struct {
		spelled protectedHit
		how     string
		err     error
	}
	found := make([]overlap, len(ask))
	var wg sync.WaitGroup
	for i, d := range ask {
		wg.Go(func() {
			o, err := lookInTime(ToolReads, d.Path, func() (overlap, error) {
				if hit := spelledHit(ws, d, protectedSpellings(d.Path), fold); hit.reason != "" || merr != nil {
					return overlap{spelled: hit, err: merr}, nil
				}
				if werr == nil && wsd.folder != filepath.Clean(ws) && !d.Strict {
					// A ws with a link in it now is not the folder that was resolved. It is
					// not followed here; the box's mount check refuses it.
					return overlap{}, nil
				}
				how, err := hm.overlap(wsd, werr, d)
				return overlap{how: how, err: err}, nil
			})
			if err != nil {
				o.err = &unreadDirError{err}
			}
			found[i] = o
		})
	}
	wg.Wait()
	for _, o := range found {
		if o.spelled.reason != "" {
			return o.spelled
		}
	}
	for i, o := range found {
		d := ask[i]
		if o.how != "" {
			how, _, _ := strings.Cut(o.how, ",")
			return protectedHit{d, how, o.how + ", " + d.What + " (" + d.Path + "), which " + d.Why}
		}
		if o.err != nil && (d.Strict || stopsAll(o.err)) {
			return protectedHit{d, "", untold(d, o.err)}
		}
	}
	return protectedHit{}
}

// stopsAll reports whether err refuses a workspace over a directory that is not
// Strict too: a disk that did not answer, and a mount table that cannot be read or
// followed, which could show any directory anywhere.
func stopsAll(err error) bool {
	var table *mountTableError
	return errors.Is(err, ErrFolderNoAnswer) || errors.As(err, &table)
}

// untold is the refusal of a workspace that cannot be compared with d because of
// err, with the step when there is one.
func untold(d ProtectedDir, err error) string {
	reason := "CuliBox cannot tell whether it shows " + d.What + " (" + d.Path + ") through a bind mount: " + err.Error()
	var unread *unreadDirError
	if !errors.As(err, &unread) {
		return reason
	}
	step := d.UnreadStep
	switch noAnswer := errors.Is(err, ErrFolderNoAnswer); {
	case step == "" && noAnswer:
		step = tryAgainOnce
	case step == "":
		return reason
	case noAnswer:
		step = tryAgainFirst + step
	}
	return reason + andStep(err, step)
}

// protectedSpellings is every path the protected directory p is compared by: the
// resolved one is where the files are; the one as spelled matters when a link in
// it could be swapped from a parent. A third: the link in its resolved parent,
// which is where a workspace that holds it is spelled when a parent is itself a
// link (macOS /var).
func protectedSpellings(p string) []string {
	spellings := []string{resolveExisting(p)}
	if abs, err := filepath.Abs(p); err == nil {
		inParent := filepath.Join(resolveExisting(filepath.Dir(abs)), filepath.Base(abs))
		for _, p := range []string{abs, inParent} {
			if !slices.Contains(spellings, p) {
				spellings = append(spellings, p)
			}
		}
	}
	return spellings
}

// spelledOverlap is the refusal of ws over d by the paths at of d, or "".
func spelledOverlap(ws string, d ProtectedDir, at []string, fold bool) string {
	return spelledHit(ws, d, at, fold).reason
}

func spelledHit(ws string, d ProtectedDir, at []string, fold bool) protectedHit {
	for _, p := range at {
		var how string
		switch {
		case pathWithin(ws, p, fold) && pathWithin(p, ws, fold):
			how = "it is"
		case pathWithin(p, ws, fold):
			how = "it contains"
		case d.Inside && pathWithin(ws, p, fold):
			how = "it is inside"
		default:
			continue
		}
		return protectedHit{d, how, how + " " + d.What + " (" + p + "), which " + d.Why}
	}
	return protectedHit{}
}

// pathWithin reports whether child is parent or below it, comparing whole
// components (so /x/ab is not within /x/a), ignoring case when fold is set.
func pathWithin(child, parent string, fold bool) bool {
	c := splitPath(child)
	p := splitPath(parent)
	if len(c) < len(p) {
		return false
	}
	for i := range p {
		if c[i] != p[i] && !(fold && strings.EqualFold(c[i], p[i])) {
			return false
		}
	}
	return true
}

func splitPath(p string) []string {
	p = filepath.Clean(p)
	if p == string(filepath.Separator) {
		return nil
	}
	return strings.Split(strings.TrimPrefix(p, string(filepath.Separator)), string(filepath.Separator))
}

// resolveExisting is p made absolute with symlinks resolved. What does not exist
// yet (a config dir before its first file) is spelled the way a resolved
// workspace would be, and a link to nothing (a disk that is not there now) is
// where it leads (WalkPath). A path that cannot be resolved stays as spelled.
func resolveExisting(p string) string {
	abs, err := filepath.Abs(p)
	if err != nil {
		return filepath.Clean(p)
	}
	real, err := diskEvalSymlinks(abs)
	if err == nil {
		return real
	}
	if os.IsNotExist(err) {
		if w, err := WalkPath(abs); err == nil {
			return w.Folder
		}
	}
	return abs
}

// ProtectedDirsFor is every host directory a boxed workspace or a box VM share
// must not overlap, built the same way for every caller (serve, the box and
// clone CLIs, doctor): the data root, the default account's config dir
// (personalDir, ~/.claude), the config bundle's source when it is another dir
// (bundleSrc, "" with the bundle off), and the directory of each config file
// (cfgFiles) and of the profiles file, every symlink hop included (FileDirs).
// programs are the files CuliBox runs (docker, colima, limactl, its own
// executable): the directory of each, every symlink hop included, is protected
// the same way. An empty entry is skipped.
func ProtectedDirsFor(dataDir string, cfgFiles []string, profilesPath, personalDir, bundleSrc string, programs ...string) []ProtectedDir {
	out := []ProtectedDir{DataDirProtected(dataDir), PersonalConfigDirProtected(personalDir)}
	if bundleSrc != "" && !sameDir(bundleSrc, personalDir) {
		out = append(out, PersonalConfigDirProtected(bundleSrc))
	}
	for _, f := range cfgFiles {
		for _, d := range FileDirs(f) {
			out = append(out, ConfigDirProtected(d))
		}
	}
	for _, d := range FileDirs(profilesPath) {
		out = append(out, ProfilesDirProtected(d))
	}
	for _, f := range programs {
		if f == "" {
			continue
		}
		for _, d := range FileDirs(f) {
			out = append(out, ProgramDirProtected(d))
		}
	}
	return DedupeProtected(out)
}

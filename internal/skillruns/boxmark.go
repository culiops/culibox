package skillruns

// The mark of a text that a box can have a hand in (Skill.BoxMayWrite,
// Rule.BoxMayWrite). Such a file is read and told whose it is like any other:
// the mark lets whoever gets it weigh its words.

import (
	"bytes"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"syscall"

	"github.com/culiops/culibox/internal/box"
	"github.com/culiops/culibox/internal/boxread"
	"github.com/culiops/culibox/internal/clone"
)

// The limits of the look at a repository's branches. Variables so a test can
// lower them.
var (
	maxPackedRefs = 8 << 20
	maxRefFolders = 1_000
	maxRefEntries = maxDirEntries
	// maxRefBytes is the most packed-refs read by one reading, in all
	// repositories: a box can plant any number of them.
	maxRefBytes = 64 << 20
)

// maxGitLine is the longest .git or commondir file read.
const maxGitLine = 8 << 10

// maxLinks is the most links judged on the way to one file: the kernel's own
// limit. A longer way is marked.
const maxLinks = 40

// boxFolder is a folder, to be compared both by its name, as a disk that folds
// names sees it, and as the folder on this disk.
type boxFolder struct {
	key  string
	info fs.FileInfo // nil when it is not there
}

func folderOf(dir string) boxFolder {
	info, _ := os.Stat(dir)
	return boxFolder{clone.FoldKey(dir), info}
}

func boxFolders(paths []string) []boxFolder {
	var out []boxFolder
	for _, p := range paths {
		if filepath.IsAbs(p) {
			out = append(out, folderOf(resolved(p)))
		}
	}
	return out
}

func onList(list []boxFolder, dir boxFolder) bool {
	return slices.ContainsFunc(list, func(f boxFolder) bool {
		return f.key == dir.key || f.info != nil && dir.info != nil && os.SameFile(f.info, dir.info)
	})
}

// parents is the folders above p, the nearest first.
func parents(p string) []string {
	var out []string
	for dir := filepath.Dir(p); ; dir = filepath.Dir(dir) {
		out = append(out, dir)
		if dir == filepath.Dir(dir) {
			return out
		}
	}
}

// boxMayWrite reports that a box can write the file really at real, or has
// written there (writtenBy), or that the file has a second name, which can be
// where a box writes. Where no box ever worked a second name is the person's own.
func (r *reading) boxMayWrite(real string) bool {
	if _, can := r.writtenBy(real); can {
		return true
	}
	if r.neverBoxed {
		return false
	}
	fi, err := os.Lstat(real)
	if err != nil {
		return true
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	return ok && st.Nlink > 1
}

// writtenBy says whether a box can write p, or has written there: p is in a
// folder, or below one, where a box works or worked. at is the folder of these
// that is nearest to p, "" when no place is to be trusted: p is in a copy, or the
// time ran out. Those folders are:
//
//   - the ones boxed in place. A box there is kept from .claude and .git alone,
//     which its guards mount read-only (internal/box); a rules file is guarded
//     only when it was there, so the box may have made one;
//   - the repositories a project copies (Project.CopiedFrom), those the host has
//     a record of work coming home into (clone.ReadImportRecord), and those
//     with a box/ branch. Nothing in them is out of reach: the work is brought in
//     by CuliBox's merge or by the person's own;
//   - the other worktrees of any of these repositories.
//
// What cannot be told is taken as written, but where no box ever worked
// (reading.neverBoxed): there only a box/ branch that can be read counts. What
// cannot be told at all, and is taken as the person's, its links too, which then
// lead where they like:
//
//   - a copy made by hand, or a second clone, of which no box/ branch is left;
//   - a folder boxed in place that was renamed or moved later: the list has its
//     old path;
//   - a repository whose project is gone, with no box/ branch left, that was
//     renamed or moved after the return (the record is kept by its path) or, on a
//     Mac, was named in another case or Unicode form than its folder has. The same
//     for a worktree that git no longer lists;
//   - a part of a box's folder that the person mounts at a second place (a bind
//     mount).
func (r *reading) writtenBy(p string) (at string, can bool) {
	switch {
	case r.fence.holds(p) || r.late():
		return "", true
	case r.fence.unsure:
		return filepath.Dir(p), true
	}
	kept := func(dir string) bool {
		return keptFromBox(strings.TrimPrefix(p[len(strings.TrimSuffix(dir, "/")):], "/"))
	}
	// The lists first, over all the folders above: they cost a comparison,
	// looking at a repository does not.
	above := parents(p)
	for _, dir := range above {
		f := folderOf(dir)
		if onList(r.copied, f) || onList(r.boxed, f) && !kept(dir) {
			return dir, true
		}
	}
	// The nearest folder that is no repository and whose record cannot be read: a
	// repository above it, whose record cannot be read either, says it better.
	doubt := ""
	for _, dir := range above {
		if r.late() {
			return "", true
		}
		// A folder boxed in place that is left here has p in what its guards keep.
		here := onList(r.boxed, folderOf(dir))
		switch g := r.repository(dir); {
		case g.copied, g.boxed && !here:
			return dir, true
		case g.git && !g.sure && !r.neverBoxed:
			r.untold = true
			return dir, true
		case !g.sure && !r.neverBoxed && doubt == "":
			r.untold, doubt = true, dir
		}
	}
	// Time that ran out during the last look leaves the answer in doubt.
	if r.late() {
		return "", true
	}
	return doubt, doubt != ""
}

// keptFromBox reports a path, told from a folder boxed in place, that the box
// there cannot write: below a folder its guards mount read-only.
func keptFromBox(rel string) bool {
	first, _, below := strings.Cut(rel, "/")
	return below && slices.Contains(box.InPlaceGuardDirs(), first)
}

// boxTurn judges the links followed on the way from path to the file at real.
// turned: one of them lies where a box can write or has written, so a box has a
// hand in which file is read. Such a link may lead only inside its bound (see
// bound): ok is false when it leads out, as when the way cannot be told (too many
// links, a step that is gone, another end than real, a link in a copy). The file
// is not read then, or a box would choose any file of the disk to be put into a
// prompt.
//
// What is left to a box: a link it brought home into a copied repository may lead
// to any file in the folder of that repository, one that git does not track and
// one of a repository nested in it included. Only a SKILL.md or a Markdown rules
// file is read by it, and it is marked.
func (r *reading) boxTurn(path, real string) (turned, ok bool) {
	at, rest, links := "/", strings.Split(path, "/"), 0
	var within []string
	for len(rest) > 0 {
		name := rest[0]
		rest = rest[1:]
		switch name {
		case "", ".":
			continue
		case "..": // of where the links led, as the kernel takes it
			at = filepath.Dir(at)
			continue
		}
		next := filepath.Join(at, name)
		fi, err := os.Lstat(next)
		switch {
		case err != nil:
			r.untold = r.untold || !absent(err) // a step that is gone was looked at
			return true, false
		case fi.Mode()&fs.ModeSymlink == 0:
			at = next
			continue
		}
		if links++; links > maxLinks {
			return true, false
		}
		if dir, can := r.writtenBy(next); can {
			if dir = r.bound(next, dir); dir == "" {
				return true, false
			}
			within = append(within, dir)
		}
		to, err := os.Readlink(next)
		if err != nil {
			r.untold = true
			return true, false
		}
		if filepath.IsAbs(to) {
			at = "/"
		}
		rest = append(strings.Split(to, "/"), rest...)
	}
	if !samePath(at, real) {
		return true, false
	}
	for _, dir := range within {
		if !under(real, dir) {
			return true, false
		}
	}
	return len(within) > 0, true
}

// bound is the folder that a link at p may not lead out of, "" when it may lead
// nowhere. at is writtenBy's: a box in place has that folder alone, and what is
// copied is the top of its repository (clone.CheckOf). A repository nearer to p
// bounds it more, as the box may have worked in that one; a .git the box made
// only takes from its own reach, and no mark hangs on this. The home folder and
// those above it bound nothing: there it is the folder below the home, if any.
func (r *reading) bound(p, at string) string {
	below := ""
	for _, dir := range parents(p) {
		if at == "" || onList(r.homes, folderOf(dir)) {
			break
		}
		if _, err := os.Lstat(filepath.Join(dir, ".git")); dir == at || !absent(err) {
			return dir
		}
		below = dir
	}
	if at == "" {
		return ""
	}
	return below
}

// gitRepo is what is known of a repository: a box's work came home into it, or a
// box works in another worktree of it. sure is false when it cannot be told; git
// says there is a .git at all.
type gitRepo struct{ copied, boxed, sure, git bool }

// repository is what is known of the folder dir as a repository.
func (r *reading) repository(dir string) gitRepo {
	rec := r.recorded(dir)
	common, ok := r.gitCommonDir(dir)
	switch {
	case !ok:
		return gitRepo{copied: rec.copied, git: true}
	case common == "":
		return rec
	}
	g := r.shared(common)
	g.copied, g.sure = g.copied || rec.copied, g.sure && rec.sure
	return g
}

// recorded is what the host's own record says of work of a box that came home
// into dir. It stays when the branches and the project are gone.
func (r *reading) recorded(dir string) gitRepo {
	if r.neverBoxed { // there are no records
		return gitRepo{sure: true}
	}
	if got, ok := r.records[dir]; ok {
		return got
	}
	_, exists, err := clone.ReadImportRecord(r.data, dir)
	r.records[dir] = gitRepo{copied: exists, sure: err == nil}
	return r.records[dir]
}

// shared is what is known of the git folder common, for all its worktrees; each
// is looked at once in a reading.
func (r *reading) shared(common string) gitRepo {
	if g, ok := r.repos[common]; ok {
		return g
	}
	r.listRepositories()
	f := folderOf(common)
	g := gitRepo{copied: onList(r.copiedGit, f), boxed: onList(r.boxedGit, f), sure: true, git: true}
	if !g.copied {
		roots, all := r.worktreeRoots(common)
		// The records first: they cost less than the branches.
		for _, root := range roots {
			if r.late() {
				all = false
				break
			}
			rec := r.recorded(root)
			if all = all && rec.sure; rec.copied {
				g.copied = true
				break
			}
		}
		if !g.copied {
			g.copied, g.sure = r.branchesUnderBox(common)
			g.sure = g.sure && all
		}
	}
	r.repos[common] = g
	return g
}

// listRepositories finds, once, the git folders of the listed folders, by which
// their other worktrees are known. A copy is of the whole repository its folder
// is in. A box in place writes its own folder, so it counts for the other
// worktrees only when that folder is the top of one.
func (r *reading) listRepositories() {
	if r.listed {
		return
	}
	r.listed = true
	for _, p := range r.copiedFrom {
		if !filepath.IsAbs(p) {
			continue
		}
		p = resolved(p)
		for _, dir := range append([]string{p}, parents(p)...) {
			common, ok := r.gitCommonDir(dir)
			if common != "" {
				r.copiedGit = append(r.copiedGit, folderOf(common))
			} else if !ok {
				r.copiedGit = append(r.copiedGit, namedGit(dir)...)
			}
			if !ok || common != "" {
				break
			}
		}
	}
	for _, p := range r.fence.boxed {
		switch common, ok := r.gitCommonDir(p); {
		case !ok:
			r.boxedGit = append(r.boxedGit, namedGit(p)...)
		case common != "":
			r.boxedGit = append(r.boxedGit, folderOf(common))
		}
	}
}

// worktreeRoots is the folders checked out from the git folder common: the one
// it lies in, and those of its worktrees, the removed ones git still lists too.
// all is false when they cannot all be told, or the time ran out.
func (r *reading) worktreeRoots(common string) (roots []string, all bool) {
	if filepath.Base(common) == ".git" {
		roots = append(roots, filepath.Dir(common))
	}
	root, err := os.OpenRoot(common)
	if err != nil {
		return roots, false
	}
	defer root.Close()
	if _, err := root.Lstat("worktrees"); absent(err) {
		return roots, true
	}
	ents, more, ok := boxread.ReadDirIn(root, "worktrees", maxRefFolders)
	all = ok && !more
	for _, e := range ents {
		if r.late() {
			return roots, false
		}
		if !e.Mode.IsDir() {
			continue
		}
		b, ok := readIn(root, path.Join("worktrees", e.Name, "gitdir"), maxGitLine)
		to := strings.TrimRight(string(b), "\r\n")
		if !ok || to == "" || strings.ContainsAny(to, "\n\x00") {
			all = false
			continue
		}
		if !filepath.IsAbs(to) {
			to = filepath.Join(common, "worktrees", e.Name, to)
		}
		roots = append(roots, filepath.Dir(to))
	}
	return roots, all
}

// gitCommonDir is the folder that holds the branches of the repository at dir,
// "" when dir is none. A .git that is a file is a worktree's or a separate git
// folder's; ok is false for any .git that does not lead to one, and for one a
// box can have written that leads where it is not followed (see gitFollow).
func (r *reading) gitCommonDir(dir string) (common string, ok bool) {
	common = filepath.Join(dir, ".git")
	fi, err := os.Lstat(common)
	switch {
	case absent(err):
		return "", true
	case err != nil:
		return "", false
	case fi.Mode().IsRegular():
		if common, ok = r.gitLeads(dir, dir, ".git", "gitdir: "); !ok {
			return "", false
		}
	case !fi.IsDir():
		return "", false
	}
	if _, err := os.Lstat(filepath.Join(common, "commondir")); absent(err) {
		return common, true
	} else if err != nil {
		return "", false
	}
	return r.gitLeads(dir, common, "commondir", "")
}

// gitLine is what the one line of dir/name names after prefix, as an absolute
// path that is not cleaned: a ".." is taken where the links lead.
func gitLine(dir, name, prefix string) (string, bool) {
	b, _, ok := boxread.ReadFile(dir, name, maxGitLine)
	if !ok {
		return "", false
	}
	to, found := strings.CutPrefix(strings.TrimRight(string(b), "\r\n"), prefix)
	if !found || to == "" || strings.ContainsAny(to, "\n\x00") {
		return "", false
	}
	if !filepath.IsAbs(to) {
		to = dir + "/" + to
	}
	return to, true
}

// gitLeads is the git folder that the one line of in/name names after prefix,
// for the repository at dir.
func (r *reading) gitLeads(dir, in, name, prefix string) (string, bool) {
	to, ok := gitLine(in, name, prefix)
	if !ok {
		return "", false
	}
	var real string
	if r.boxMade(dir) || r.boxMade(in) {
		if real, ok = r.gitFollow(dir, to); !ok {
			return "", false
		}
	} else if to, err := filepath.EvalSymlinks(to); err == nil {
		real = to
	} else {
		return "", false
	}
	if _, err := os.Lstat(filepath.Join(real, "HEAD")); err != nil {
		return "", false
	}
	return real, true
}

// boxMade reports a folder whose .git or commondir a box can have written: one
// in, or below, a folder that was boxed in place. Nothing else gets such a file
// from a box: a copy is not read, and a merge carries no .git.
func (r *reading) boxMade(dir string) bool {
	return !r.neverBoxed && (r.fence.unsure ||
		slices.ContainsFunc(r.fence.boxed, func(b string) bool { return under(dir, b) || under(dir, resolved(b)) }))
}

// gitFollow is the folder really at to, a path a box chose. The path may be on
// a mount that never answers, so it is compared as text first, and each step
// before it is looked at: only towards, or into, a listed folder, the folder
// dir, or the .git of a repository around dir.
func (r *reading) gitFollow(dir, to string) (string, bool) {
	allowed := []string{dir}
	for _, p := range parents(dir) {
		allowed = append(allowed, filepath.Join(p, ".git"))
	}
	for _, p := range slices.Concat(r.fence.boxed, r.copiedFrom) {
		if filepath.IsAbs(p) {
			allowed = append(allowed, filepath.Clean(p), resolved(p))
		}
	}
	within := func(p string) bool { return slices.ContainsFunc(allowed, func(a string) bool { return under(p, a) }) }
	at, rest, links := "/", strings.Split(to, "/"), 0
	for len(rest) > 0 {
		name := rest[0]
		rest = rest[1:]
		switch name {
		case "", ".":
			continue
		case "..": // of where the links led, as the kernel takes it
			at = filepath.Dir(at)
			continue
		}
		next := filepath.Join(at, name)
		if !within(next) && !slices.ContainsFunc(allowed, func(a string) bool { return under(a, next) }) {
			return "", false
		}
		fi, err := os.Lstat(next)
		switch {
		case err != nil:
			return "", false
		case fi.Mode()&fs.ModeSymlink == 0:
			at = next
			continue
		}
		if links++; links > maxLinks {
			return "", false
		}
		led, err := os.Readlink(next)
		if err != nil {
			return "", false
		}
		if filepath.IsAbs(led) {
			at = "/"
		}
		rest = append(strings.Split(led, "/"), rest...)
	}
	return at, within(at)
}

// namedGit is the git folder that the .git file of dir names, by its words
// alone, none of them looked for on the disk: that of a worktree's repository.
// It can only add a repository to those that count as a box's, so a worktree
// that is boxed still counts for its repository.
func namedGit(dir string) []boxFolder {
	to, ok := gitLine(dir, ".git", "gitdir: ")
	if !ok {
		return nil
	}
	to = filepath.Clean(to)
	if up := filepath.Dir(to); filepath.Base(up) == "worktrees" {
		to = filepath.Dir(up)
	}
	return []boxFolder{{key: clone.FoldKey(to)}}
}

// branchesUnderBox looks for a branch under box/ in the git folder common,
// loose or packed. One that is found counts, whatever else could not be read.
func (r *reading) branchesUnderBox(common string) (has, sure bool) {
	root, err := os.OpenRoot(common)
	if err != nil {
		return false, false
	}
	defer root.Close()
	has, sure = looseUnderBox(root)
	if has {
		return true, true
	}
	// Branches kept in another format are not read here.
	if _, err := root.Lstat("reftable"); !absent(err) {
		sure = false
	}
	fi, err := root.Lstat("packed-refs")
	switch {
	case absent(err):
		return false, sure
	case err != nil || r.refBytes+fi.Size() > int64(maxRefBytes):
		return false, false
	}
	r.refBytes += fi.Size()
	b, ok := readIn(root, "packed-refs", maxPackedRefs)
	return bytes.Contains(b, []byte(" refs/heads/box/")), sure && ok
}

// looseUnderBox is branchesUnderBox for the branches that are files of their own.
func looseUnderBox(root *os.Root) (has, sure bool) {
	const loose = "refs/heads/box"
	switch fi, err := root.Lstat(loose); {
	case absent(err):
		return false, true
	case err != nil, fi.Mode()&fs.ModeSymlink != 0:
		return false, false
	case !fi.IsDir(): // a branch named box, with none under it
		return false, true
	}
	folders := []string{loose}
	for i := 0; i < len(folders); i++ {
		ents, more, ok := boxread.ReadDirIn(root, folders[i], maxRefEntries)
		for _, e := range ents {
			if !e.Mode.IsDir() {
				return true, true
			}
			if len(folders) > maxRefFolders {
				return false, false
			}
			folders = append(folders, path.Join(folders[i], e.Name))
		}
		if !ok || more {
			return false, false
		}
	}
	return false, true
}

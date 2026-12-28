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
// where a box writes.
func (r *reading) boxMayWrite(real string) bool {
	if _, can := r.writtenBy(real); can {
		return true
	}
	fi, err := os.Lstat(real)
	if err != nil {
		return true
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	return ok && st.Nlink > 1
}

// writtenBy says whether a box can write p, or has written there: p is in a
// folder, or below one, where a box works or worked. at is the folder that box
// works in, "" when no place is to be trusted: p is in a copy, or the time ran
// out. Those folders are:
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
// What cannot be told is taken as written. What cannot be told at all, and is
// taken as the person's: a copy made by hand of which no box/ branch is left;
// on a Mac, a repository whose project is gone and was named in another case or
// Unicode form than its folder has, with no box/ branch left; the same for a
// worktree that git no longer lists, as the record is kept by its path; and a
// part of a box's folder that the person mounts at a second place (a bind
// mount).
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
	for _, dir := range above {
		if r.late() {
			return "", true
		}
		// A folder boxed in place that is left here has p in what its guards keep.
		here := onList(r.boxed, folderOf(dir))
		if g := r.repository(dir); !g.sure || g.copied || g.boxed && !here {
			return dir, true
		}
	}
	// Time that ran out during the last look leaves the answer in doubt.
	return "", r.late()
}

// keptFromBox reports a path, told from a folder boxed in place, that the box
// there cannot write: below a folder its guards mount read-only.
func keptFromBox(rel string) bool {
	first, _, below := strings.Cut(rel, "/")
	return below && slices.Contains(box.InPlaceGuardDirs(), first)
}

// boxTurn judges the links followed on the way from path to the file at real.
// turned: one of them lies where a box can write or has written, so a box has a
// hand in which file is read. Such a link may lead only inside the folder that
// box works in, or its repository: ok is false when it leads out, as when the
// way cannot be told (too many links, a step that is gone, another end than
// real, a link in a copy). The file is not read then, or a box would choose any
// file of the disk to be put into a prompt.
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
			return true, false
		case fi.Mode()&fs.ModeSymlink == 0:
			at = next
			continue
		}
		if links++; links > maxLinks {
			return true, false
		}
		if dir, can := r.writtenBy(next); can {
			if dir == "" {
				return true, false
			}
			within = append(within, dir)
		}
		to, err := os.Readlink(next)
		if err != nil {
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
		if !under(real, dir) && !under(real, r.repositoryOf(dir)) {
			return true, false
		}
	}
	return len(within) > 0, true
}

// repositoryOf is the top of the repository dir is in, dir itself when there is
// none below the home folder: a home that is a repository bounds nothing.
func (r *reading) repositoryOf(dir string) string {
	for _, d := range append([]string{dir}, parents(dir)...) {
		if under(r.home, d) {
			break
		}
		if _, err := os.Lstat(filepath.Join(d, ".git")); err == nil {
			return d
		}
	}
	return dir
}

// gitRepo is what is known of a repository: a box's work came home into it, or a
// box works in another worktree of it. sure is false when it cannot be told.
type gitRepo struct{ copied, boxed, sure bool }

// repository is what is known of the folder dir as a repository.
func (r *reading) repository(dir string) gitRepo {
	copied := r.recorded(dir)
	common, ok := gitCommonDir(dir)
	switch {
	case !ok:
		return gitRepo{copied: copied}
	case common == "":
		return gitRepo{copied: copied, sure: true}
	}
	g := r.shared(common)
	g.copied = g.copied || copied
	return g
}

// recorded reports that work of a box came home into dir, by the host's own
// record of it, which stays when the branches and the project are gone. A record
// that cannot be read counts.
func (r *reading) recorded(dir string) bool {
	if got, ok := r.records[dir]; ok {
		return got
	}
	_, exists, err := clone.ReadImportRecord(r.data, dir)
	r.records[dir] = exists || err != nil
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
	g := gitRepo{copied: onList(r.copiedGit, f), boxed: onList(r.boxedGit, f), sure: true}
	if !g.copied {
		roots, all := worktreeRoots(common)
		// The records first: they cost less than the branches.
		if slices.ContainsFunc(roots, r.recorded) {
			g.copied = true
		} else {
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
			common, ok := gitCommonDir(dir)
			if common != "" {
				r.copiedGit = append(r.copiedGit, folderOf(common))
			}
			if !ok || common != "" {
				break
			}
		}
	}
	for _, p := range r.fence.boxed {
		if common, ok := gitCommonDir(p); ok && common != "" {
			r.boxedGit = append(r.boxedGit, folderOf(common))
		}
	}
}

// worktreeRoots is the folders checked out from the git folder common: the one
// it lies in, and those of its worktrees, the removed ones git still lists too.
// all is false when they cannot all be told.
func worktreeRoots(common string) (roots []string, all bool) {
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
// folder's; ok is false for any .git that does not lead to one.
func gitCommonDir(dir string) (common string, ok bool) {
	common = filepath.Join(dir, ".git")
	fi, err := os.Lstat(common)
	switch {
	case absent(err):
		return "", true
	case err != nil:
		return "", false
	case fi.Mode().IsRegular():
		if common, ok = gitLeads(dir, ".git", "gitdir: "); !ok {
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
	return gitLeads(common, "commondir", "")
}

// gitLeads is the git folder that the one line of dir/name names after prefix.
func gitLeads(dir, name, prefix string) (string, bool) {
	b, _, ok := boxread.ReadFile(dir, name, maxGitLine)
	if !ok {
		return "", false
	}
	to, found := strings.CutPrefix(strings.TrimRight(string(b), "\r\n"), prefix)
	if !found || to == "" || strings.ContainsAny(to, "\n\x00") {
		return "", false
	}
	if !filepath.IsAbs(to) {
		to = dir + "/" + to // not cleaned: a ".." is taken where the links lead
	}
	real, err := filepath.EvalSymlinks(to)
	if err != nil {
		return "", false
	}
	if _, err := os.Stat(filepath.Join(real, "HEAD")); err != nil {
		return "", false
	}
	return real, true
}

// branchesUnderBox looks for a branch under box/ in the git folder common,
// loose or packed.
func (r *reading) branchesUnderBox(common string) (has, sure bool) {
	root, err := os.OpenRoot(common)
	if err != nil {
		return false, false
	}
	defer root.Close()
	// Branches kept in another format are not read here.
	if _, err := root.Lstat("reftable"); !absent(err) {
		return false, false
	}
	const loose = "refs/heads/box"
	switch fi, err := root.Lstat(loose); {
	case absent(err):
	case err != nil, fi.Mode()&fs.ModeSymlink != 0:
		return false, false
	case fi.IsDir(): // a file is a branch named box, with none under it
		folders := []string{loose}
		for i := 0; i < len(folders); i++ {
			ents, more, ok := boxread.ReadDirIn(root, folders[i], maxRefEntries)
			if !ok || more {
				return false, false
			}
			for _, e := range ents {
				if !e.Mode.IsDir() {
					return true, true
				}
				if len(folders) > maxRefFolders {
					return false, false
				}
				folders = append(folders, path.Join(folders[i], e.Name))
			}
		}
	}
	fi, err := root.Lstat("packed-refs")
	switch {
	case absent(err):
		return false, true
	case err != nil || r.refBytes+fi.Size() > int64(maxRefBytes):
		return false, false
	}
	r.refBytes += fi.Size()
	b, ok := readIn(root, "packed-refs", maxPackedRefs)
	return bytes.Contains(b, []byte(" refs/heads/box/")), ok
}

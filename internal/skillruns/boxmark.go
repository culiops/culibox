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
)

// maxGitLine is the longest .git or commondir file read.
const maxGitLine = 8 << 10

// maxLinks is the most links judged on the way to one file: the kernel's own
// limit. A longer way is marked.
const maxLinks = 40

// boxFolder is a folder a box works or worked in, to be compared both by its
// name, as a disk that folds names sees it, and as the folder on this disk.
type boxFolder struct {
	key  string
	info fs.FileInfo // nil when it is not there
}

func boxFolders(paths []string) []boxFolder {
	var out []boxFolder
	for _, p := range paths {
		if filepath.IsAbs(p) {
			dir := resolved(p)
			info, _ := os.Stat(dir)
			out = append(out, boxFolder{clone.FoldKey(dir), info})
		}
	}
	return out
}

// boxMayWrite reports that a box can write the file really at real, or has
// written there: the file is in a folder, or below one, where a box works or
// worked, and is not what a box is kept from there. Those folders are the ones
// boxed in place, the repositories a project copies (Project.CopiedFrom), and
// every repository with a box/ branch, into which a box's work has come home.
// The same is asked of every link followed on the way to the file (boxMayTurn).
// What cannot be told is marked. A repository whose box/ branches were deleted
// by hand, and whose project is gone, cannot be told from one no box touched.
func (r *reading) boxMayWrite(real string) bool {
	if r.fence.unsure {
		return true
	}
	for dir := filepath.Dir(real); ; dir = filepath.Dir(dir) {
		info, _ := os.Stat(dir)
		key := clone.FoldKey(dir)
		is := func(f boxFolder) bool {
			return f.key == key || f.info != nil && info != nil && os.SameFile(f.info, info)
		}
		inPlace := slices.ContainsFunc(r.boxed, is)
		worked := inPlace || slices.ContainsFunc(r.copied, is)
		if !worked {
			has, sure := r.boxBranches(dir)
			if !sure {
				return true
			}
			worked = has
		}
		if worked && !keptFromBox(strings.TrimPrefix(real[len(strings.TrimSuffix(dir, "/")):], "/"), inPlace) {
			return true
		}
		if dir == filepath.Dir(dir) {
			return false
		}
	}
}

// boxMarks is the mark of the file read at real, which was asked for as path:
// a box can write that file, or has written there, or could have chosen it by a
// link on the way.
func (r *reading) boxMarks(path, real string) bool {
	return r.boxMayWrite(real) || r.boxMayTurn(path, real)
}

// boxMayTurn reports that a box could have chosen what path leads to: a link
// followed on the way lies at a place a box can write or has written, by the
// rule for a file (boxMayWrite) or in a copy it works on. Also when the way
// cannot be told: too many links, or it no longer ends at real.
func (r *reading) boxMayTurn(path, real string) bool {
	at, rest, links := "/", strings.Split(path, "/"), 0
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
			return true
		case fi.Mode()&fs.ModeSymlink == 0:
			at = next
			continue
		}
		if links++; links > maxLinks || r.fence.holds(next) || r.boxMayWrite(next) {
			return true
		}
		to, err := os.Readlink(next)
		if err != nil {
			return true
		}
		if filepath.IsAbs(to) {
			at = "/"
		}
		rest = append(strings.Split(to, "/"), rest...)
	}
	return !samePath(at, real)
}

// keptFromBox reports a path, told from a folder a box works in, that a box is
// kept from however it works there: by the guards of a box in the folder itself
// (internal/box) and by the merge that brings a copy's work home
// (internal/clone). Only at the folder's top, as the guards are. The guards hold
// a rules file only when it is there, so a box in the folder may have made one.
func keptFromBox(rel string, inPlace bool) bool {
	first, _, below := strings.Cut(rel, "/")
	if below {
		return slices.Contains(box.InPlaceGuardDirs(), first) && slices.Contains(clone.MergeDenyDirs, first)
	}
	return !inPlace && slices.Contains(box.InPlaceGuardFiles(), first) && slices.Contains(clone.MergeDenyNames, first)
}

// boxBranches reports that dir is a repository with a branch under box/; sure
// is false when that cannot be told. Plain files are read, git is never run.
func (r *reading) boxBranches(dir string) (has, sure bool) {
	if got, ok := r.branches[dir]; ok {
		return got[0], got[1]
	}
	if common, ok := gitCommonDir(dir); ok {
		has, sure = false, true
		if common != "" {
			has, sure = branchesUnderBox(common)
		}
	}
	r.branches[dir] = [2]bool{has, sure}
	return has, sure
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
func branchesUnderBox(common string) (has, sure bool) {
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
	if _, err := root.Lstat("packed-refs"); absent(err) {
		return false, true
	}
	b, ok := readIn(root, "packed-refs", maxPackedRefs)
	return bytes.Contains(b, []byte(" refs/heads/box/")), ok
}

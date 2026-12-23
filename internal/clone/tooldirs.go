package clone

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"

	"github.com/culiops/culibox/internal/box"
)

// A program folder of the Library is mounted into box sessions and its programs
// run there by name (#437), so nothing a box wrote may land in one without a
// person. Two things bring a box's files into clone_of by themselves: the docs
// that come home and the opt-in merge. Both ask this rule, after every older
// one, and the review list names the same files.

// toolEntriesMax is how many entries directly in a program folder are read for
// links. The Library refuses a folder with more.
const toolEntriesMax = 1000

// toolRule says which paths of one repository a program folder holds or runs.
type toolRule struct {
	all   bool       // every path: a folder is the repository or holds it
	under [][]string // the folders below the repository and what their programs link to, as path components
	// err: a folder could not be read, so what its programs link to is unknown.
	// The caller refuses, after the paths the rule does know.
	err error
	// unlisted: err is why the list of the folders itself is not known.
	unlisted bool
}

// errWhat is what t.err stopped, for the refusal.
func (t toolRule) errWhat() string {
	if t.unlisted {
		return "cannot tell which " + box.ToolFolderKind + "s your Library holds"
	}
	return "cannot check what your Library's programs link to"
}

// listedToolRule is newToolRule for a list that may have failed (listErr). The
// "/" such a list holds back every path with is left out: the refusal then gives
// listErr as its reason and not a folder that is not there. The folders that are
// known stay the reason for their own paths.
func listedToolRule(of string, dirs []string, listErr error) toolRule {
	if listErr == nil {
		return newToolRule(of, dirs)
	}
	var known []string
	for _, d := range dirs {
		if d != "/" {
			known = append(known, d)
		}
	}
	t := newToolRule(of, known)
	t.err, t.unlisted = listErr, true
	return t
}

// newToolRule is the rule of the repository of for the program folders dirs
// (absolute paths). Both sides are compared as given and with their links
// resolved, letter case ignored on every system (on a disk that keeps case
// apart, a folder that differs only in case is held back as well, the safe
// side), and by identity for a second mount of the same disk. A folder that is
// not there counts too: the branch checked out now may not have it, and a merge
// would make it. Not matched: another Unicode normalization of a name, and a
// folder mounted by itself at a second path, with nothing of the repository
// above it.
//
// An entry directly in a folder is a program a box calls by name, so one that
// is a link holds back its target too. Links deeper in the folder, and what a
// program calls, are not followed.
func newToolRule(of string, dirs []string) toolRule {
	return toolRuleWith(of, dirs, os.Stat, box.ToolReads)
}

// toolRuleWith is newToolRule with the stat it compares identities by and the
// time limits of its reads. A folder whose disk does not answer is t.err, and is
// held back by its path alone. The folders are read together, so all of one dead
// disk cost one limit.
func toolRuleWith(of string, dirs []string, stat func(string) (fs.FileInfo, error), reads *box.FolderReads) toolRule {
	var t toolRule
	repo := newToolRepo(of, stat)
	dirs = slices.DeleteFunc(slices.Clone(dirs), func(d string) bool {
		return !filepath.IsAbs(d) // resolving it would name a folder of the daemon's own
	})
	for _, dir := range dirs {
		t.addPath(repo, dir)
	}
	if t.all {
		return toolRule{all: true} // nothing the disk could add
	}
	found := make([]toolRule, len(dirs))
	var wg sync.WaitGroup
	for i, dir := range dirs {
		wg.Go(func() {
			r, err := box.ReadFolder(reads, dir, func() (toolRule, error) { return repo.ruleOf(dir), nil })
			if err != nil {
				r.err = err
			}
			if r.err != nil {
				r.err = fmt.Errorf("%s %s: %w", box.ToolFolderKind, dir, r.err)
			}
			found[i] = r
		})
	}
	wg.Wait()
	for _, r := range found {
		if r.all {
			return toolRule{all: true}
		}
		t.under = append(t.under, r.under...)
		if r.err != nil {
			t.err = r.err
		}
	}
	return t
}

// ruleOf is the rule of the one folder dir, as the disk has it.
func (r toolRepo) ruleOf(dir string) toolRule {
	var t toolRule
	for _, d := range toolSpellings(dir) {
		t.add(r, d)
		t.all = t.all || r.in(d)
	}
	if t.all {
		return t // nothing a link could add
	}
	leads, err := toolLinks(dir)
	t.err = err
	for _, p := range leads {
		t.add(r, p)
	}
	return t
}

// addPath holds back what the path of the folder dir says without the disk.
func (t *toolRule) addPath(repo toolRepo, dir string) {
	dc := absComps(dir)
	for _, o := range repo.paths {
		if foldPrefix(dc, o) {
			t.all = true
		} else if foldPrefix(o, dc) {
			t.under = append(t.under, dc[len(o):])
		}
	}
}

// add holds back p, an absolute path, when it is at or below the repository.
func (t *toolRule) add(repo toolRepo, p string) {
	if rel, ok := repo.rel(p); ok {
		if len(rel) == 0 {
			t.all = true
		} else {
			t.under = append(t.under, rel)
		}
	}
}

// denied reports whether rel, a repo-relative path, is at or under a held-back
// path, or at a parent of one: a link or a file there would send that path
// elsewhere.
func (t toolRule) denied(rel string) bool {
	if t.all {
		return true
	}
	if len(t.under) == 0 {
		return false
	}
	comps := strings.Split(rel, "/")
	for _, u := range t.under {
		if foldPrefix(u, comps) || foldPrefix(comps, u) {
			return true
		}
	}
	return false
}

// toolRepo is the repository side of the comparison.
type toolRepo struct {
	paths [][]string    // its spellings, as components
	ids   []fs.FileInfo // it and the folders above it, itself first; nil when they cannot be read
	stat  func(string) (fs.FileInfo, error)
}

func newToolRepo(of string, stat func(string) (fs.FileInfo, error)) toolRepo {
	r := toolRepo{stat: stat}
	sp := toolSpellings(of)
	for _, s := range sp {
		r.paths = append(r.paths, absComps(s))
	}
	if _, err := stat(of); err == nil {
		r.ids, _ = ancestorIDs(sp[len(sp)-1], stat)
	}
	return r
}

// rel is p as components below the repository, none for the repository itself.
func (r toolRepo) rel(p string) ([]string, bool) {
	pc := absComps(p)
	for _, o := range r.paths {
		if foldPrefix(o, pc) {
			return pc[len(o):], true
		}
	}
	if len(r.ids) == 0 {
		return nil, false
	}
	for cur := p; ; cur = filepath.Dir(cur) {
		if fi, err := r.stat(cur); err == nil && os.SameFile(fi, r.ids[0]) {
			return pc[len(absComps(cur)):], true
		}
		if cur == filepath.Dir(cur) {
			return nil, false
		}
	}
}

// in reports whether the repository is the folder d or lies in it.
func (r toolRepo) in(d string) bool {
	dc := absComps(d)
	for _, o := range r.paths {
		if foldPrefix(dc, o) {
			return true
		}
	}
	fi, err := r.stat(d)
	if err != nil {
		return false
	}
	for _, id := range r.ids {
		if os.SameFile(fi, id) {
			return true
		}
	}
	return false
}

// toolSpellings is p and its resolved form. A path that cannot be resolved is
// compared as given: the Library holds its folders resolved, so that is the
// form that counts.
func toolSpellings(p string) []string {
	ps, err := spellings(p)
	if err != nil {
		return []string{filepath.Clean(p)}
	}
	return ps
}

func absComps(p string) []string {
	return strings.FieldsFunc(filepath.ToSlash(p), func(r rune) bool { return r == '/' })
}

// toolLinks is where the links directly in the folder dir lead: every link on
// the way (one replaced leads elsewhere) and the end, there or not. A folder
// that is not there has none, also when a file is in its place or above it. A
// link that loops has no end, and one that runs through a file ends where it
// would if the file were a folder: neither runs anything now, and a change that
// makes it run something changes one of these paths. A folder or a link that
// cannot be read, and a folder with too many entries, are an error.
func toolLinks(dir string) ([]string, error) {
	// O_DIRECTORY: a pipe put in the folder's place would block the open.
	f, err := os.OpenFile(dir, os.O_RDONLY|syscall.O_DIRECTORY, 0)
	if errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR) {
		return nil, nil
	}
	if err != nil {
		return nil, linkReason(err)
	}
	defer f.Close()
	ents, err := f.ReadDir(toolEntriesMax + 1)
	if err != nil && !errors.Is(err, io.EOF) {
		return nil, linkReason(err)
	}
	if len(ents) > toolEntriesMax {
		return nil, fmt.Errorf("it holds more than %d entries", toolEntriesMax)
	}
	var out []string
	for _, e := range ents {
		if e.Type()&fs.ModeSymlink == 0 {
			continue
		}
		end, err := walkPath(filepath.Join(dir, e.Name()), func(link string) { out = append(out, link) })
		if errors.Is(err, syscall.ELOOP) {
			continue
		}
		if err != nil && end == "" {
			return nil, fmt.Errorf("the link %s cannot be followed: %w", e.Name(), linkReason(err))
		}
		out = append(out, end)
	}
	return out, nil
}

// linkReason is err without its path: the message names the folder already.
func linkReason(err error) error {
	var pe *fs.PathError
	if errors.As(err, &pe) {
		return pe.Err
	}
	return err
}

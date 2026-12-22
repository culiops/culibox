package clone

import (
	"path/filepath"
	"strings"
)

// A program folder of the Library is mounted into box sessions and its programs
// run there by name (#437), so nothing a box wrote may land in one without a
// person. Two things bring a box's files into clone_of by themselves: the docs
// that come home and the opt-in merge. Both ask hostRules.stageOne, which asks
// this rule; the review list names the same files.

// toolRule says which paths of one repository lie in a program folder.
type toolRule struct {
	all   bool       // a folder is the repository or holds it: every path does
	under [][]string // the folders below the repository, as path components
}

// newToolRule is the rule of the repository of for the program folders dirs
// (absolute paths). Both sides are compared as given and with their links
// resolved. A folder that is not there counts too: the branch checked out now
// may not have it, and a merge would make it. Letter case is ignored on every
// system: on a disk that keeps case apart, a folder that differs only in case
// is then held back as well, which is the safe side.
func newToolRule(of string, dirs []string) toolRule {
	var t toolRule
	ofs := toolSpellings(of)
	for _, dir := range dirs {
		if !filepath.IsAbs(dir) {
			continue // resolving it would name a folder of the daemon's own
		}
		for _, d := range toolSpellings(dir) {
			for _, o := range ofs {
				switch {
				case foldPrefix(d, o):
					t.all = true
				case foldPrefix(o, d):
					t.under = append(t.under, d[len(o):])
				}
			}
		}
	}
	return t
}

// toolSpellings is p and its resolved form, each as path components. A path
// that cannot be resolved is compared as given: the Library holds its folders
// resolved, so that is the form that counts.
func toolSpellings(p string) [][]string {
	ps, err := spellings(p)
	if err != nil {
		ps = []string{filepath.Clean(p)}
	}
	out := make([][]string, len(ps))
	for i, s := range ps {
		out[i] = strings.FieldsFunc(filepath.ToSlash(s), func(r rune) bool { return r == '/' })
	}
	return out
}

// denied reports whether rel, a repo-relative path, is at or under a program
// folder, or at a parent of one: a link or a file there would send the
// folder's path elsewhere.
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
